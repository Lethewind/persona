import { describe, expect, it } from "vitest";
import { RECENT_DEFAULT } from "./sidebar-recent";
import type { PublicPlacements } from "./ui-placements-client";
import { orderPlacementGroup } from "./ui-placements-effective";
import { scopeLayers, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  releasedBackgroundActivitySpec,
  releasedComposerActionsSpec,
  releasedComposerDraftToolsSpec,
  releasedComposerSavedPromptsSpec,
  releasedComposerStatusBarSpec,
  releasedComposerTrailingSpec,
  releasedConversationChromeSpec,
  releasedConversationHeaderSpec,
  releasedMessageFooterSpec,
  releasedMessageMoreSpec,
  releasedMessageProcessBlocksSpec,
  releasedSidebarAgentsSpec,
  releasedSidebarConversationsSpec,
  releasedSidebarFooterSpec,
  releasedSidebarHeaderSpec,
  type MessageMoreMount,
} from "../views/ui-placements-released";
import { WEB_UI_PLACEMENTS_RELEASED, type UIPlacementReleasedRegion } from "./ui-placements-released.gen";
import {
  resolveRegionPlacements,
  type ReleasedRegionSpec,
} from "./ui-placements-resolve";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementMountID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementCountRule,
  type UIPlacementEntry,
  type UIPlacementResolvedBucket,
  type UIPlacementResolvedEntry,
  type UIPlacementVisibility,
} from "./ui-placements-wire";
import { projectAgentRowMenu } from "../views/agents/agent-row-menu-placements";
import {
  AGENTS_DIRECTORY_COMPACT_DEFAULTS,
  AGENTS_DIRECTORY_DEFAULTS,
  AGENTS_DIRECTORY_ENTRY_IDS,
  AGENTS_DIR_NEW_AGENT,
  AGENTS_DIR_NEW_TERMINAL,
  AGENTS_DIR_SHELL,
  AGENTS_DIR_TERMINAL_HISTORY,
  projectAgentsDirectory,
  type ProjectedAgentsDirectory,
} from "../views/agents/agents-directory-placements";
import { projectAgentsHistory, releasedAgentsHistorySpec } from "../views/agents/agents-history-placements";
import { projectAgentsLaunchBar } from "../views/agents/agents-launch-bar-placements";
import { projectConversationTaskTray } from "../views/assistant/conversation-task-tray-placements";
import { projectRoutinesAttention } from "../views/assistant/routines-attention-placements";
import { projectSchedulesAutomationToolbar, projectUsageTaskOutcomesRow } from "../views/assistant/schedules-automation-placements";
import { projectTaskOutcomes } from "../views/assistant/task-outcomes-placements";
import { projectAgyAccountPlacements } from "../views/chat/agy-account-placements";
import { projectBackgroundActivity } from "../views/chat/background-activity-placements";
import { projectCheckpointFork } from "../views/chat/checkpoint-fork-placements";
import { projectCompactWindow } from "../views/chat/compact-window-placements";
import { COMPOSER_ACTIONS_REGION } from "../views/chat/composer-actions-placements";
import { COMPOSER_STATUS_BAR_REGION } from "../views/chat/composer-status-bar-placements";
import { resolveComposerLayout, type ComposerScene } from "../views/chat/composer-layout/resolve";
import {
  releasedComposerQuotaRingSpec,
} from "../views/chat/composer-quota-ring-placements";
import { projectConversationChrome } from "../views/chat/conversation-chrome-placements";
import {
  CONVERSATION_HEADER_REGION,
  CONVERSATION_TASKS,
  conversationHeaderPlacementBinding,
  projectConversationHeaderPlacements,
  projectConversationTasks,
  resolveConversationHeaderPlacements,
  type PlacementID as ConversationHeaderEntryID,
} from "../views/chat/conversation-header-placements";
import {
  attachmentsMenuPlacementBinding,
  fixedChatKeys,
  headerActionsPlacementBinding,
  headerOverflowPlacementBinding,
} from "../views/chat/fixed-chat-placements";
import {
  messageMorePlacementBinding,
  messageMoreVisibility,
  resolveMessageFooterPlacements,
} from "../views/chat/message-footer-placements";
import {
  projectBackgroundActivityFolded,
  projectMessageProcessBlocks,
} from "../views/chat/message-process-blocks-placements";
import { projectRewind } from "../views/chat/rewind-placements";
import { projectNavRailBucket } from "../views/chat/nav-rail-bucket-placements";
import { projectQueueWait } from "../views/chat/queue-wait-placements";
import {
  releasedSelectionToolbarSpec,
  resolveSelectionToolbarPlacements,
} from "../views/chat/selection-toolbar-placements";
import { projectHealthStarter } from "../views/health-starter-placements";
import { projectInboxDetailToolbar } from "../views/inbox/inbox-detail-toolbar-placements";
import { projectInboxListToolbar } from "../views/inbox/inbox-list-toolbar-placements";
import { projectWebPreviewToolbar } from "../views/link/web-preview-toolbar-placements";
import {
  LINK_ROUTING_CHOOSE_MACHINE,
  LINK_ROUTING_REMEMBER_RULE,
  projectLinkRouting,
} from "../views/link/link-routing-placements";
import { projectDevicesActions } from "../views/machines/devices-actions-placements";
import { projectOnlineMeetings } from "../views/meetings/online-meetings-placements";
import { projectMessagesWorkspaceToolbar } from "../views/messages/messages-workspace-placements";
import { projectOverviewHeader } from "../views/overview-header-placements";
import { projectPagePin } from "../views/page-pin-placements";
import { projectMobileTabBar, releasedMobileTabBarSpec } from "../views/phone-tab-bar-placements";
import { projectFileBrowserToolbar, projectTouchedOnlyPlacement } from "../views/session/files/file-browser-toolbar-placements";
import { projectFilePreviewToolbar } from "../views/session/files/file-preview-toolbar-placements";
import { projectWorkspaceTabs } from "../views/session/files/workspace-tabs-placements";
import { projectMeetingAutoJoin } from "../views/settings/integrations/meeting-auto-join-placements";
import { projectAssistantMigration } from "../views/settings-v2/assistant-migration-placements";
import {
  releasedSidebarConversationMenuSpec,
  resolveSidebarConversationMenuPlacements,
} from "../views/sidebar-conversation-menu-placements";
import {
  projectSidebarHoverCard,
  releasedSidebarHoverCardSpec,
} from "../views/sidebar-hover-card-placements";
import {
  NAV_FULLSCREEN,
  projectSidebarAgents,
  projectSidebarConversations,
  projectSidebarFooter,
  projectSidebarHeader,
} from "../views/sidebar-placements";
import { projectSpacesActions } from "../views/spaces/spaces-actions-placements";
import { projectTasksBoardToolbar } from "../views/tasks/tasks-board-toolbar-placements";
import { projectTasksDetailToolbar } from "../views/tasks/tasks-detail-toolbar-placements";
import { projectTasksDirectionOkr } from "../views/tasks/tasks-direction-okr-placements";
import { projectTerminalActions } from "../views/terminal/terminal-actions-placements";
import { projectUsagePopover } from "../views/usage-popover-placements";
import { projectWorkspaceBoard } from "../views/workspace-board/workspace-board-placements";
import { projectWorkspaceNewTab } from "../views/workspace-new-tab-placements";
import { projectWorktreeActions } from "../views/worktree-actions-placements";
import { projectFixedPlacements, type FixedPlacementBinding } from "./ui-placements-fixed";
import { attachmentActionsPlacementBinding, attachmentPreviewToolsPlacementBinding } from "../views/chat/attachment-tools-placements";
import { sideChatActionsPlacementBinding } from "../views/chat/side-chat-placements";
import { pinnedMessagePlacementBinding } from "../views/chat/pinned-message-placements";
import { publishedPagesPlacementBinding } from "../views/artifacts/published-pages-placements";
import { knowledgeToolbarPlacementBinding } from "../views/knowledge/knowledge-toolbar-placements";
import { poolStudioPlacementBinding } from "../views/settings/pool-studio-placements";
import { screenSharingPlacementBinding } from "../views/machines/screen-sharing-placements";
import { desktopChromePlacementBinding } from "../views/shell/overlays/desktop-chrome-placements";

const FIXED_BINDINGS: readonly FixedPlacementBinding[] = [
  attachmentPreviewToolsPlacementBinding,
  attachmentActionsPlacementBinding,
  sideChatActionsPlacementBinding,
  pinnedMessagePlacementBinding,
  publishedPagesPlacementBinding,
  knowledgeToolbarPlacementBinding,
  poolStudioPlacementBinding,
  screenSharingPlacementBinding,
  desktopChromePlacementBinding,
];

const SCOPES = ["web:regular", "web:compact"] as const;
type WebScope = (typeof SCOPES)[number];
const FORM_FACTORS: ReadonlyArray<{ scope: WebScope; formFactor: UIPlacementFormFactor }> = [
  { scope: "web:regular", formFactor: "regular" },
  { scope: "web:compact", formFactor: "compact" },
];
const MESSAGE_MORE_MOUNTS: readonly MessageMoreMount[] = ["desktop", "context", "side"];

const COVERED_REGIONS = new Set<string>();
const SKIPPED_CATALOG_REGIONS: Readonly<Record<string, string>> = {};

function generatedRegion(regionId: string, scope: WebScope): UIPlacementReleasedRegion {
  const byScope = WEB_UI_PLACEMENTS_RELEASED[regionId];
  expect(byScope, `missing region ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  const region = byScope?.[scope];
  expect(region, `missing scope ${scope} for ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  return region!;
}

function makeAllPinnedLimitPlacements(regionId: string, scope: WebScope, ids: readonly string[], limit: number): PublicPlacements {
  const entries = ids.map((id) => ({
    id,
    visibility: "pinned" as UIPlacementVisibility,
    binding: { hosts: ["web" as const] },
  }));
  const bucket = {
    scope,
    region_id: regionId,
    limit,
    entries,
  };
  return {
    layout: {
      version: 1,
      baseline: [bucket],
      overrides: [],
    },
    recommendation: {
      version: 1,
      baseline: [bucket],
    },
    effective: [bucket],
  } as unknown as PublicPlacements;
}

function assertSpecMatchesGenerated(
  spec: ReleasedRegionSpec<string>,
  scope: WebScope,
  options?: { expectedGeneratedLimit?: number },
): void {
  const gen = generatedRegion(spec.regionId, scope);
  expect(spec.countRule).toBe(gen.count_rule);
  if (options?.expectedGeneratedLimit !== undefined) {
    expect(spec.limit).toBeUndefined();
    expect(gen.limit).toBe(options.expectedGeneratedLimit);
  } else {
    expect(spec.limit).toBe(gen.limit);
  }
  expect(spec.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
    gen.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility })),
  );
}

function fixedBindingToReleasedSpec(binding: {
  readonly region: string;
  readonly shipped: "pinned" | "more";
  readonly entries: Readonly<Record<string, "hidden" | { readonly key: string; readonly defaultVisibility: "hidden"; readonly shipped?: "pinned" | "more" }>>;
}): ReleasedRegionSpec<string> {
  return {
    regionId: binding.region,
    countRule: "none",
    entries: Object.entries(binding.entries).map(([id, entry]) => ({
      id,
      visibility: typeof entry === "string" ? binding.shipped : (entry.shipped ?? binding.shipped),
    })),
  };
}

describe("Web hand-written released specs vs ui-placements-released.gen.ts (21 shared-resolver regions)", () => {
  const simpleRegions: ReadonlyArray<{
    name: string;
    build: () => ReleasedRegionSpec<string>;
    expectedGeneratedLimit?: number;
  }> = [
    { name: "core/conversation.header-actions", build: () => fixedBindingToReleasedSpec(headerActionsPlacementBinding) },
    { name: "core/conversation.header-overflow", build: () => fixedBindingToReleasedSpec(headerOverflowPlacementBinding) },
    { name: "core/conversation.chrome", build: releasedConversationChromeSpec },
    { name: "core/composer.actions", build: releasedComposerActionsSpec },
    { name: "core/composer.attachments-menu", build: () => fixedBindingToReleasedSpec(attachmentsMenuPlacementBinding) },
    { name: "core/composer.status-bar", build: releasedComposerStatusBarSpec },
    { name: "core/composer.draft-tools", build: releasedComposerDraftToolsSpec },
    {
      name: "core/composer.trailing-actions",
      build: () => {
        const voice = releasedComposerTrailingSpec();
        const ring = releasedComposerQuotaRingSpec();
        return { ...voice, entries: [...voice.entries, ...ring.entries] };
      },
    },
    { name: "core/message.footer", build: releasedMessageFooterSpec },
    { name: "core/message.selection-toolbar", build: releasedSelectionToolbarSpec },
    { name: "core/navigation.mobile-tab-bar", build: releasedMobileTabBarSpec },
    { name: "core/agents.history-actions", build: releasedAgentsHistorySpec },
    { name: "core/navigation.sidebar-header", build: releasedSidebarHeaderSpec },
    {
      name: "core/navigation.sidebar-conversations",
      build: releasedSidebarConversationsSpec,
      // Known intentional difference: catalog sets default limit 5; hand-written spec omits limit and falls back to RECENT_DEFAULT.
      expectedGeneratedLimit: RECENT_DEFAULT,
    },
    { name: "core/navigation.sidebar-agents", build: releasedSidebarAgentsSpec },
    { name: "core/navigation.sidebar-footer", build: releasedSidebarFooterSpec },
    { name: "core/navigation.sidebar-conversation-menu", build: releasedSidebarConversationMenuSpec },
    { name: "core/navigation.sidebar-hover-card", build: releasedSidebarHoverCardSpec },
  ];

  for (const item of simpleRegions) {
    COVERED_REGIONS.add(item.name);
    it.each(SCOPES)(`matches generated catalog for ${item.name} (%s)`, (scope) => {
      const spec = item.build();
      expect(spec.regionId).toBe(item.name);
      assertSpecMatchesGenerated(spec, scope, {
        expectedGeneratedLimit: item.expectedGeneratedLimit,
      });
    });
  }

  COVERED_REGIONS.add("core/message.more");
  it.each(SCOPES)("matches generated catalog for core/message.more across desktop/context/side mounts (%s)", (scope) => {
    const gen = generatedRegion("core/message.more", scope);
    for (const mount of MESSAGE_MORE_MOUNTS) {
      const spec = releasedMessageMoreSpec(mount);
      expect(spec.regionId).toBe("core/message.more");
      expect(spec.countRule).toBe(gen.count_rule);
      expect(spec.limit).toBe(gen.limit);
      expect(spec.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
        gen.entries.map((entry) => ({
          id: entry.id,
          visibility: entry.mounts?.[mount]?.visibility ?? entry.visibility,
        })),
      );
    }
  });

  COVERED_REGIONS.add("core/message.process-blocks");
  it.each(SCOPES)("matches generated catalog for core/message.process-blocks (%s)", (scope) => {
    const gen = generatedRegion("core/message.process-blocks", scope);
    const bgSpec = releasedBackgroundActivitySpec();
    const blocksSpec = releasedMessageProcessBlocksSpec();
    expect(bgSpec.regionId).toBe("core/message.process-blocks");
    expect(blocksSpec.regionId).toBe("core/message.process-blocks");
    expect(bgSpec.countRule).toBe(gen.count_rule);
    expect(blocksSpec.countRule).toBe(gen.count_rule);
    expect(bgSpec.limit).toBe(gen.limit);
    expect(blocksSpec.limit).toBe(gen.limit);
    const combined = [...bgSpec.entries, ...blocksSpec.entries];
    expect(combined.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
      gen.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility })),
    );
  });

  COVERED_REGIONS.add(CONVERSATION_HEADER_REGION);
  it.each([
    { scope: "web:regular" as const, formFactor: "regular" as const, logicalWidth: 1024 },
    { scope: "web:compact" as const, formFactor: "compact" as const, logicalWidth: 390 },
  ])("matches generated catalog for core/conversation.header via real call site (%s)", ({ scope, formFactor, logicalWidth }) => {
    const gen = generatedRegion(CONVERSATION_HEADER_REGION, scope);
    const specMeta = releasedConversationHeaderSpec([], () => "more", formFactor);
    expect(specMeta.regionId).toBe(gen.region_id);
    expect(specMeta.countRule).toBe(gen.count_rule);
    expect(specMeta.limit).toBe(gen.limit);

    const allHeaderIds = Object.keys(conversationHeaderPlacementBinding.entries) as ConversationHeaderEntryID[];
    const offered = allHeaderIds.map((id) => ({ id, onSelect: () => {} }));
    const resolved = resolveConversationHeaderPlacements(logicalWidth, offered, undefined);

    const expectedPinned = gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id);
    const expectedMore = gen.entries.filter((e) => e.visibility === "more").map((e) => e.id);
    const expectedHidden = gen.entries.filter((e) => e.visibility === "hidden").map((e) => e.id);

    expect(resolved.toolbar.map((a) => a.key)).toEqual(expectedPinned);
    expect(resolved.overflow.map((a) => a.key)).toEqual(expectedMore);
    expect([...resolved.hiddenIds]).toEqual(expectedHidden);

    const visibilityById = new Map<string, UIPlacementVisibility>();
    for (const action of resolved.toolbar) visibilityById.set(action.key, "pinned");
    for (const action of resolved.overflow) visibilityById.set(action.key, "more");
    for (const id of resolved.hiddenIds) visibilityById.set(id, "hidden");
    expect(visibilityById.size).toBe(gen.entries.length);
    for (const entry of gen.entries) {
      expect(visibilityById.get(entry.id)).toBe(entry.visibility);
    }

    const limited = resolveConversationHeaderPlacements(logicalWidth, offered, {
      compact: { entries: [], limit: 1 },
      regular: { entries: [], limit: 1 },
    });
    expect(limited.toolbar.map((a) => a.key)).toEqual(expectedPinned.slice(0, 1));
    expect(limited.overflow.map((a) => a.key)).toEqual([...expectedPinned.slice(1), ...expectedMore]);

    for (const entry of gen.entries) {
      if (entry.visibility === "pinned") continue;
      const singlePinned = resolveConversationHeaderPlacements(logicalWidth, offered, {
        compact: { entries: [{ id: entry.id as ConversationHeaderEntryID, visibility: "pinned" }] },
        regular: { entries: [{ id: entry.id as ConversationHeaderEntryID, visibility: "pinned" }] },
      });
      const expectedWithEntryPinned = gen.entries
        .filter((e) => e.visibility === "pinned" || e.id === entry.id)
        .map((e) => e.id);
      expect(singlePinned.toolbar.map((a) => a.key)).toEqual(expectedWithEntryPinned);
    }
  });

  it("skips dynamic region core/composer.saved-prompts which is absent from the static catalog", () => {
    const spec = releasedComposerSavedPromptsSpec();
    expect(spec.regionId).toBe("core/composer.saved-prompts");
    expect(spec.allowDynamicIds).toBe(true);
    expect(WEB_UI_PLACEMENTS_RELEASED[spec.regionId]).toBeUndefined();
  });
});

describe("Web secondary placement projectors (placements = undefined) vs ui-placements-released.gen.ts (secondary regions)", () => {
  function checkSecondary(
    regionId: string,
    verify: (params: {
      scope: WebScope;
      formFactor: UIPlacementFormFactor;
      gen: UIPlacementReleasedRegion;
      limitProbe: PublicPlacements;
    }) => void,
  ): void {
    COVERED_REGIONS.add(regionId);
    it.each(FORM_FACTORS)(`matches generated catalog for ${regionId} ($scope)`, ({ scope, formFactor }) => {
      const gen = generatedRegion(regionId, scope);
      expect(gen.limit).toBeUndefined();
      const limitProbe = makeAllPinnedLimitPlacements(regionId, scope, gen.entries.map((e) => e.id), 0);
      verify({ scope, formFactor, gen, limitProbe });
    });
  }

  function assertBooleanVisibility(
    gen: UIPlacementReleasedRegion,
    actualShown: Readonly<Record<string, boolean>>,
  ): void {
    const expected = Object.fromEntries(gen.entries.map((e) => [e.id, e.visibility !== "hidden"]));
    expect(actualShown).toEqual(expected);
  }

  function assertTriStateVisibility(
    gen: UIPlacementReleasedRegion,
    actual: Readonly<Record<string, UIPlacementVisibility>>,
  ): void {
    const expected = Object.fromEntries(gen.entries.map((e) => [e.id, e.visibility]));
    expect(actual).toEqual(expected);
  }

  function assertObservedCountRule(expected: UIPlacementCountRule, observed: UIPlacementCountRule): void {
    expect(observed).toBe(expected);
  }

  // 1. core/conversation.checkpoint-fork
  checkSecondary("core/conversation.checkpoint-fork", ({ formFactor, gen, limitProbe }) => {
    const res = projectCheckpointFork(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.checkpoint-fork-adopt": res.showAdopt,
      "core/conversation.checkpoint-fork-discard": res.showDiscard,
    });
    const lim = projectCheckpointFork(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showAdopt && lim.showDiscard ? "none" : "truncate");
  });

  // 2. core/conversation.rewind
  checkSecondary("core/conversation.rewind", ({ formFactor, gen, limitProbe }) => {
    const res = projectRewind(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/conversation.rewind-turn": res.showTurn });
    const lim = projectRewind(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showTurn ? "none" : "truncate");
  });

  // 3. core/conversation.compact-window
  checkSecondary("core/conversation.compact-window", ({ formFactor, gen, limitProbe }) => {
    const res = projectCompactWindow(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.compact-window-override": res.override,
      "core/conversation.compact-window-apply-global": res.applyGlobal,
    });
    const lim = projectCompactWindow(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.override && lim.applyGlobal ? "none" : "truncate");
  });

  // 4. core/conversation.background-drawer
  checkSecondary("core/conversation.background-drawer", ({ formFactor, gen, limitProbe }) => {
    const res = projectBackgroundActivity(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.background-mark-seen": res.showMarkSeen,
      "core/conversation.background-open-routines": res.showOpenRoutines,
    });
    const lim = projectBackgroundActivity(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showMarkSeen && lim.showOpenRoutines ? "none" : "truncate");
  });

  // 5. core/model.agy-accounts
  checkSecondary("core/model.agy-accounts", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgyAccountPlacements(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/model.agy-manage-accounts": res.showManageAccounts });
    const lim = projectAgyAccountPlacements(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showManageAccounts ? "none" : "truncate");
  });

  // 6. core/conversation.task-tray
  checkSecondary("core/conversation.task-tray", ({ formFactor, gen, limitProbe }) => {
    const res = projectConversationTaskTray(undefined, formFactor);
    const capsuleIds = res.capsuleOrder.map((k) => `core/conversation.task-tray-${k}`);
    assertBooleanVisibility(gen, {
      "core/conversation.task-tray-bar": res.showBar,
      "core/conversation.decision-reply-images": res.showDecisionReplyImages,
      ...Object.fromEntries(
        gen.entries
          .filter((e) => e.id !== "core/conversation.task-tray-bar" && e.id !== "core/conversation.decision-reply-images")
          .map((e) => [e.id, capsuleIds.includes(e.id)]),
      ),
    });
    expect(capsuleIds).toEqual(
      gen.entries
        .filter((e) => e.id !== "core/conversation.task-tray-bar" && e.id !== "core/conversation.decision-reply-images" && e.visibility !== "hidden")
        .map((e) => e.id),
    );
    const lim = projectConversationTaskTray(limitProbe, formFactor);
    // Catalog retains count_rule="truncate" (guarded), while Web intentionally ignores limit on this no-More region (#42371).
    expect(gen.count_rule).toBe("truncate");
    // The probe pins every capsule and the decision-reply image button.
    expect(lim.showDecisionReplyImages).toBe(true);
    expect(lim.capsuleOrder.map((k) => `core/conversation.task-tray-${k}`)).toEqual(
      gen.entries.map((e) => e.id).filter((id) => id !== "core/conversation.task-tray-bar" && id !== "core/conversation.decision-reply-images"),
    );
  });

  // 7. core/files.preview-toolbar
  checkSecondary("core/files.preview-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectFilePreviewToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const headerSet = new Set([
      "core/files.view-mode",
      "core/files.edit",
      "core/files.review-comments",
      "core/files.publish-review",
      "core/files.preview-reload",
      "core/files.preview-history",
    ]);
    expect(res.pinned).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectFilePreviewToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length > 0 ? "overflow" : "none");
  });

  // 8. core/usage.popover
  checkSecondary("core/usage.popover", ({ formFactor, gen, limitProbe }) => {
    const res = projectUsagePopover(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/usage.refresh": res.showRefresh,
      "core/usage.view-toggle": res.showViewToggle,
      "core/usage.scale-toggle": res.showScaleToggle,
      "core/usage.pinned-bar": res.showPinnedBar,
      "core/usage.reset-timeline": res.showResetTimeline,
      "core/usage.unconnected": res.showUnconnected,
    });
    const headerIds = new Set(["core/usage.refresh", "core/usage.view-toggle", "core/usage.scale-toggle"]);
    expect(res.headerActionOrder).toEqual(
      gen.entries.filter((e) => headerIds.has(e.id) && e.visibility !== "hidden").map((e) => e.id),
    );
    const lim = projectUsagePopover(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.headerActionOrder.length === 3 ? "none" : "truncate");
  });

  // 9. core/usage.task-outcomes
  checkSecondary("core/usage.task-outcomes", ({ formFactor, gen, limitProbe }) => {
    const res = projectTaskOutcomes(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/usage.task-outcomes.filter-all": res.filterAllVisible,
      "core/usage.task-outcomes.filter-upgraded": res.filterUpgradedVisible,
      "core/usage.task-outcomes.filter-unknown": res.filterUnknownVisible,
      "core/usage.task-outcomes.filter-open": res.filterOpenVisible,
      "core/usage.task-outcomes.nature-filter": res.natureVisible,
      "core/usage.task-outcomes.type-filter": res.typeFilterVisible,
      "core/usage.task-outcomes.open-detail": res.openDetailVisible,
      "core/usage.task-outcomes.project": res.projectVisible,
      "core/usage.task-outcomes.model": res.modelVisible,
      "core/usage.task-outcomes.sort": res.sortVisible,
      "core/usage.task-outcomes.focus": res.focusVisible,
      "core/usage.task-outcomes.search": res.searchVisible,
      "core/usage.task-outcomes.rework": res.reworkVisible,
      "core/usage.task-outcomes.order": res.orderVisible,
      "core/usage.task-outcomes.reset": res.resetVisible,
      "core/usage.task-outcomes.original": res.originalVisible,
    });
    const lim = projectTaskOutcomes(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.filterAllVisible && lim.openDetailVisible ? "none" : "truncate");
  });

  // 10. core/shell.side-workspace
  checkSecondary("core/shell.side-workspace", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceNewTab(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/shell.side-workspace-new-tab": res.newTab });
    const lim = projectWorkspaceNewTab(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.newTab ? "none" : "truncate");
  });

  // 11. core/inbox.list-toolbar
  checkSecondary("core/inbox.list-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectInboxListToolbar(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/inbox.filters": res.showFilters,
      "core/inbox.search": res.showSearch,
      "core/inbox.folders": res.showFolders,
      "core/inbox.source-scopes": res.showSourceScopes,
      "core/inbox.history": res.showHistory,
      "core/inbox.history-refresh": res.showHistoryRefresh,
      "core/inbox.selection-actions": res.showSelectionActions,
    });
    expect(res.visible).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    const listSet = new Set(["core/inbox.filters", "core/inbox.search", "core/inbox.folders"]);
    expect(res.listOrder).toEqual(gen.entries.filter((e) => listSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    const lim = projectInboxListToolbar(limitProbe, formFactor);
    // Catalog retains count_rule="truncate" (HarmonyOS has a More menu), while Web intentionally ignores limit on this no-More region (#42371).
    expect(gen.count_rule).toBe("truncate");
    expect(lim.visible).toEqual(res.visible);
  });

  // 12. core/agents.directory-actions
  checkSecondary("core/agents.directory-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentsDirectory(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(AGENTS_DIRECTORY_ENTRY_IDS).toEqual(gen.entries.map((e) => e.id));
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const toolbarSet = new Set([
      "core/agents.directory-terminal-history",
      "core/agents.directory-new-agent",
      "core/agents.directory-new-terminal",
      "core/agents.directory-shell",
    ]);
    expect(res.toolbarOrder).toEqual(
      gen.entries.filter((e) => toolbarSet.has(e.id) && e.visibility === "pinned").map((e) => e.id),
    );
    const lim = projectAgentsDirectory(limitProbe, formFactor);
    // AgentsDirectory has no overflow menu for Terminal History, so limit=0 spills every other entry to more while keeping Terminal History pinned (#42371).
    expect(gen.count_rule).toBe("overflow");
    expect(lim.visibility[AGENTS_DIR_TERMINAL_HISTORY]).toBe("pinned");
    for (const e of gen.entries) {
      if (e.id === AGENTS_DIR_TERMINAL_HISTORY) continue;
      expect(lim.visibility[e.id as keyof typeof lim.visibility], e.id).toBe("more");
    }
  });

  // 13. core/agents.row-menu
  checkSecondary("core/agents.row-menu", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentRowMenu(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectAgentRowMenu(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 14. core/agents.worktree-actions
  checkSecondary("core/agents.worktree-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorktreeActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectWorktreeActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 15. core/agents.workspace-board-toolbar
  checkSecondary("core/agents.workspace-board-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceBoard(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const cardSet = new Set([
      "core/agents.board-move",
      "core/agents.board-pin",
      "core/agents.board-rename",
      "core/agents.board-reorder",
    ]);
    expect(res.cardMenuOrder).toEqual(
      gen.entries.filter((e) => cardSet.has(e.id) && e.visibility !== "hidden").map((e) => e.id),
    );
    const lim = projectWorkspaceBoard(limitProbe, formFactor);
    const allMore = gen.entries.every((e) => lim.visibility[e.id as keyof typeof lim.visibility] === "more");
    assertObservedCountRule(gen.count_rule, allMore ? "overflow" : "none");
  });

  // 16. core/agents.launch-bar
  checkSecondary("core/agents.launch-bar", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentsLaunchBar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectAgentsLaunchBar(limitProbe, formFactor);
    const allMore = gen.entries.every((e) => lim.visibility[e.id as keyof typeof lim.visibility] === "more");
    assertObservedCountRule(gen.count_rule, allMore ? "overflow" : "none");
  });

  // 17. core/files.browser-toolbar
  checkSecondary("core/files.browser-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectFileBrowserToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    expect(projectTouchedOnlyPlacement(undefined, formFactor).shown).toBe(
      gen.entries.find((e) => e.id === "core/files.touched-only")?.visibility !== "hidden",
    );
    const lim = projectFileBrowserToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 18. core/files.workspace-tabs
  checkSecondary("core/files.workspace-tabs", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceTabs(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectWorkspaceTabs(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 19. core/terminal.history-and-pane-actions
  checkSecondary("core/terminal.history-and-pane-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectTerminalActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectTerminalActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 20. core/inbox.detail-toolbar
  checkSecondary("core/inbox.detail-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectInboxDetailToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const headerSet = new Set([
      "core/inbox.link-task",
      "core/inbox.create-todo",
      "core/inbox.open-source",
      "core/inbox.hand-off",
    ]);
    expect(res.pinnedHeader).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.moreHeader).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectInboxDetailToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinnedHeader.length === 0 && lim.moreHeader.length === 4 ? "overflow" : "none");
  });

  // 21. core/overview.header
  checkSecondary("core/overview.header", ({ formFactor, gen, limitProbe }) => {
    const res = projectOverviewHeader(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/overview.follow-all": res.showFollowAll });
    const lim = projectOverviewHeader(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showFollowAll ? "none" : "truncate");
  });

  // 22. core/tasks.board-toolbar
  checkSecondary("core/tasks.board-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksBoardToolbar(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/tasks.board-find": res.showBoardFind,
      "core/tasks.open-detail": res.showOpenDetail,
      "module/task-workspace/board-mode": res.showBoardMode,
      "module/task-workspace/panorama": res.visible.includes("module/task-workspace/panorama"),
    });
    expect(res.visible).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    const lim = projectTasksBoardToolbar(limitProbe, formFactor);
    // The probe explicitly pins every entry, including the opt-in panorama.
    // Web has no More menu, so even at limit zero all those choices stay visible (#42371).
    expect(gen.count_rule).toBe("truncate");
    expect(lim.visible).toEqual(gen.entries.map((entry) => entry.id));
  });

  // 23. core/tasks.direction-okr
  checkSecondary("core/tasks.direction-okr", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksDirectionOkr(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "module/task-workspace/direction-okr": res.shown,
    });
    const lim = projectTasksDirectionOkr(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 24. core/tasks.detail-toolbar
  checkSecondary("core/tasks.detail-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksDetailToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const nonHeader = new Set([
      "core/tasks.open-deliverables",
      "core/tasks.watch-info",
      "core/tasks.story-diagram",
      "core/tasks.agent-steps",
      ...gen.entries.map((e) => e.id).filter((id) => id.startsWith("core/tasks.story-")),
    ]);
    expect(res.pinnedHeader).toEqual(gen.entries.filter((e) => !nonHeader.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.moreHeader).toEqual(gen.entries.filter((e) => !nonHeader.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectTasksDetailToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinnedHeader.length === 0 && lim.moreHeader.length > 0 ? "overflow" : "none");
  });

  // 25. core/schedules.automation-toolbar
  checkSecondary("core/schedules.automation-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectSchedulesAutomationToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    expect(projectUsageTaskOutcomesRow(undefined, formFactor).usageTaskOutcomesRowVisible).toBe(
      gen.entries.find((e) => e.id === "core/schedules.usage-task-outcomes")?.visibility === "pinned",
    );
    const lim = projectSchedulesAutomationToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 26. core/schedules.attention
  checkSecondary("core/schedules.attention", ({ formFactor, gen, limitProbe }) => {
    const res = projectRoutinesAttention(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/schedules.attention-open-chat": res.showOpenChat,
      "core/schedules.attention-discuss-main": res.showDiscussMain,
      "core/schedules.attention-mark-handled": res.showMarkHandled,
      "core/schedules.attention-mark-seen": res.showMarkSeen,
      "core/schedules.attention-toggle-quiet": res.showToggleQuiet,
    });
    const lim = projectRoutinesAttention(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showOpenChat && lim.showToggleQuiet ? "none" : "truncate");
  });

  // 27. core/devices.actions
  checkSecondary("core/devices.actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectDevicesActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectDevicesActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 28. core/projects.spaces-actions
  checkSecondary("core/projects.spaces-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectSpacesActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.activeOrder).toEqual(gen.entries.filter((e) => e.visibility !== "hidden").map((e) => e.id));
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectSpacesActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 29. core/messages.workspace-toolbar
  checkSecondary("core/messages.workspace-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectMessagesWorkspaceToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectMessagesWorkspaceToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 30. core/settings.meeting-auto-join
  checkSecondary("core/settings.meeting-auto-join", ({ formFactor, gen, limitProbe }) => {
    const res = projectMeetingAutoJoin(undefined, formFactor);
    assertBooleanVisibility(gen, { "module/lark/meeting-auto-join": res.shown });
    const lim = projectMeetingAutoJoin(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 30b. core/settings.assistant-migration
  checkSecondary("core/settings.assistant-migration", ({ formFactor, gen, limitProbe }) => {
    const res = projectAssistantMigration(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/assistant-migration": res.shown });
    const lim = projectAssistantMigration(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 31. core/media.online-meetings
  checkSecondary("core/media.online-meetings", ({ formFactor, gen, limitProbe }) => {
    const res = projectOnlineMeetings(undefined, formFactor);
    assertBooleanVisibility(gen, { "module/recording/online-meetings": res.shown });
    const lim = projectOnlineMeetings(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 32. core/media.health-starter
  checkSecondary("core/media.health-starter", ({ formFactor, gen, limitProbe }) => {
    const res = projectHealthStarter(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "module/health/starter-prompts": res.prompts,
      "module/health/starter-retry": res.retry,
    });
    const lim = projectHealthStarter(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.prompts && lim.retry ? "none" : "truncate");
  });

  // 32b. core/conversation.nav-rail-bucket
  checkSecondary("core/conversation.nav-rail-bucket", ({ formFactor, gen, limitProbe }) => {
    const res = projectNavRailBucket(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.nav-rail-bucket-jump": res.jump,
      "core/conversation.nav-rail-bucket-retry": res.retry,
    });
    const lim = projectNavRailBucket(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.jump && lim.retry ? "none" : "truncate");
  });

  // 32c. core/navigation.page-pin
  checkSecondary("core/navigation.page-pin", ({ formFactor, gen, limitProbe }) => {
    const res = projectPagePin(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/navigation.pin-to-sidebar": res.showPin,
    });
    const lim = projectPagePin(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showPin ? "none" : "truncate");
  });

  // 32d. core/conversation.queue-wait
  checkSecondary("core/conversation.queue-wait", ({ formFactor, gen, limitProbe }) => {
    const res = projectQueueWait(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.queue-view-output": res.showViewOutput,
    });
    const lim = projectQueueWait(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showViewOutput ? "none" : "truncate");
  });

  // 33. core/web-and-document-preview.toolbar
  checkSecondary("core/web-and-document-preview.toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectWebPreviewToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectWebPreviewToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // cross-machine link routing: both entries are hidden by default; the projection is the positive gate.
  checkSecondary("core/link-routing", ({ formFactor, gen, limitProbe }) => {
    const res = projectLinkRouting(undefined, formFactor);
    assertBooleanVisibility(gen, {
      [LINK_ROUTING_CHOOSE_MACHINE]: res.showChooseMachine,
      [LINK_ROUTING_REMEMBER_RULE]: res.showRememberRule,
    });
    const lim = projectLinkRouting(limitProbe, formFactor);
    expect(lim.showChooseMachine).toBe(true);
    expect(lim.showRememberRule).toBe(true);
  });

  // 34-42. controls that keep their place
  for (const binding of FIXED_BINDINGS) {
    checkSecondary(binding.region, ({ formFactor, gen, limitProbe }) => {
      assertBooleanVisibility(gen, projectFixedPlacements(binding, undefined, formFactor));
      const lim = projectFixedPlacements(binding, limitProbe, formFactor);
      assertObservedCountRule(gen.count_rule, Object.values(lim).every(Boolean) ? "none" : "truncate");
    });
  }
});

function buildAllReleasedRegions(scope: WebScope): UIPlacementResolvedBucket[] {
  const resolved: UIPlacementResolvedBucket[] = [];
  for (const [regionId, byScope] of Object.entries(WEB_UI_PLACEMENTS_RELEASED)) {
    const gen = byScope[scope];
    if (!gen) continue;
    const hasMounts = gen.entries.some((e) => e.mounts !== undefined);
    if (hasMounts) {
      const mountNames = new Set<string>();
      for (const e of gen.entries) {
        if (e.mounts) {
          for (const m of Object.keys(e.mounts)) mountNames.add(m);
        }
      }
      for (const mount of mountNames) {
        resolved.push({
          scope: uIPlacementScope(gen.scope),
          region_id: uIPlacementRegionID(regionId),
          mount: uIPlacementMountID(mount),
          count_rule: gen.count_rule,
          ...(gen.limit !== undefined ? { limit: gen.limit } : {}),
          ...(gen.variant !== undefined ? { variant: uIPlacementVariantID(gen.variant) } : {}),
          entries: gen.entries.map((e) => ({
            id: uIPlacementID(e.id),
            visibility: e.mounts?.[mount]?.visibility ?? e.visibility,
            ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
            ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
            source: "released" as const,
          })),
        });
      }
    } else {
      resolved.push({
        scope: uIPlacementScope(gen.scope),
        region_id: uIPlacementRegionID(regionId),
        count_rule: gen.count_rule,
        ...(gen.limit !== undefined ? { limit: gen.limit } : {}),
        ...(gen.variant !== undefined ? { variant: uIPlacementVariantID(gen.variant) } : {}),
        entries: gen.entries.map((e) => ({
          id: uIPlacementID(e.id),
          visibility: e.visibility,
          ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
          ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
          source: "released" as const,
        })),
      });
    }
  }
  return resolved;
}

const SECONDARY_PROJECTORS: ReadonlyArray<
  [string, (p: PublicPlacements | undefined, f: UIPlacementFormFactor) => unknown]
> = [
  ["core/conversation.checkpoint-fork", projectCheckpointFork],
  ["core/conversation.nav-rail-bucket", projectNavRailBucket],
  ["core/conversation.queue-wait", projectQueueWait],
  ["core/navigation.page-pin", projectPagePin],
  ["core/conversation.rewind", projectRewind],
  ["core/conversation.compact-window", projectCompactWindow],
  ["core/conversation.background-drawer", projectBackgroundActivity],
  ["core/model.agy-accounts", projectAgyAccountPlacements],
  ["core/conversation.task-tray", projectConversationTaskTray],
  ["core/files.preview-toolbar", projectFilePreviewToolbar],
  ["core/usage.popover", projectUsagePopover],
  ["core/usage.task-outcomes", projectTaskOutcomes],
  ["core/shell.side-workspace", projectWorkspaceNewTab],
  ["core/inbox.list-toolbar", projectInboxListToolbar],
  ["core/agents.directory-actions", projectAgentsDirectory],
  ["core/agents.row-menu", projectAgentRowMenu],
  ["core/agents.worktree-actions", projectWorktreeActions],
  ["core/agents.workspace-board-toolbar", projectWorkspaceBoard],
  ["core/agents.launch-bar", projectAgentsLaunchBar],
  ["core/files.browser-toolbar", projectFileBrowserToolbar],
  ["core/files.workspace-tabs", projectWorkspaceTabs],
  ["core/terminal.history-and-pane-actions", projectTerminalActions],
  ["core/inbox.detail-toolbar", projectInboxDetailToolbar],
  ["core/overview.header", projectOverviewHeader],
  ["core/tasks.board-toolbar", projectTasksBoardToolbar],
  ["core/tasks.direction-okr", projectTasksDirectionOkr],
  ["core/tasks.detail-toolbar", projectTasksDetailToolbar],
  ["core/schedules.automation-toolbar", projectSchedulesAutomationToolbar],
  ["core/schedules.attention", projectRoutinesAttention],
  ["core/devices.actions", projectDevicesActions],
  ["core/projects.spaces-actions", projectSpacesActions],
  ["core/messages.workspace-toolbar", projectMessagesWorkspaceToolbar],
  ["core/settings.meeting-auto-join", projectMeetingAutoJoin],
  ["core/settings.assistant-migration", projectAssistantMigration],
  ["core/media.online-meetings", projectOnlineMeetings],
  ["core/media.health-starter", projectHealthStarter],
  ["core/web-and-document-preview.toolbar", projectWebPreviewToolbar],
  ["core/link-routing", (placements, formFactor) => projectLinkRouting(placements, formFactor)],
  ...FIXED_BINDINGS.map((binding): [string, (p: PublicPlacements | undefined, f: UIPlacementFormFactor) => unknown] =>
    [binding.region, (placements, formFactor) => projectFixedPlacements(binding, placements, formFactor)]),
];

describe("All-released server resolved vs placements = undefined across all regions × regular/compact", () => {
  const RESOLVED_COVERED_REGIONS = new Set<string>();

  function makeAllReleasedResolvedSnapshot(scope: WebScope): PublicPlacements {
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") },
        revision: uIPlacementRevision("rev-all-released"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "rec-all-released",
        baseline: [],
      },
      effective: [],
      resolved: buildAllReleasedRegions(scope),
    };
  }

  function checkAllReleased(
    regionIds: string | readonly string[],
    verify: (params: {
      scope: WebScope;
      formFactor: UIPlacementFormFactor;
      snapshot: PublicPlacements;
    }) => void,
  ): void {
    const ids = typeof regionIds === "string" ? [regionIds] : regionIds;
    for (const id of ids) RESOLVED_COVERED_REGIONS.add(id);
    const label = ids.join(" + ");
    it.each(FORM_FACTORS)(`all-released resolved matches no-layout-edits for ${label} ($scope)`, ({ scope, formFactor }) => {
      verify({ scope, formFactor, snapshot: makeAllReleasedResolvedSnapshot(scope) });
    });
  }

  // 21 shared-resolver regions
  checkAllReleased(CONVERSATION_HEADER_REGION, ({ formFactor, snapshot }) => {
    const logicalWidth = formFactor === "compact" ? 390 : 1024;
    const allHeaderIds = Object.keys(conversationHeaderPlacementBinding.entries) as ConversationHeaderEntryID[];
    const offered = allHeaderIds.map((id) => ({ id, onSelect: () => {} }));
    const projected = projectConversationHeaderPlacements(
      snapshot.layout,
      snapshot.recommendation,
      snapshot.effective,
      snapshot.resolved,
    );
    const fromResolved = resolveConversationHeaderPlacements(logicalWidth, offered, projected);
    const fromUndef = resolveConversationHeaderPlacements(logicalWidth, offered, undefined);
    expect(fromResolved.toolbar.map((a) => ({ key: a.key, variant: a.variant }))).toEqual(
      fromUndef.toolbar.map((a) => ({ key: a.key, variant: a.variant })),
    );
    expect(fromResolved.overflow.map((a) => a.key)).toEqual(fromUndef.overflow.map((a) => a.key));
    expect([...fromResolved.overflowIds]).toEqual([...fromUndef.overflowIds]);
    expect([...fromResolved.hiddenIds]).toEqual([...fromUndef.hiddenIds]);
    expect(
      projectConversationTasks(snapshot.layout, snapshot.recommendation, snapshot.effective, snapshot.resolved)[formFactor],
    ).toBe(
      projectConversationTasks(snapshot.layout, snapshot.recommendation, undefined, undefined)[formFactor],
    );
  });

  checkAllReleased("core/conversation.header-actions", ({ formFactor, snapshot }) => {
    expect(fixedChatKeys([], headerActionsPlacementBinding, snapshot.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerActionsPlacementBinding, undefined, formFactor),
    );
  });

  checkAllReleased("core/conversation.header-overflow", ({ formFactor, snapshot }) => {
    expect(fixedChatKeys([], headerOverflowPlacementBinding, snapshot.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerOverflowPlacementBinding, undefined, formFactor),
    );
  });

  checkAllReleased("core/conversation.chrome", ({ formFactor, snapshot }) => {
    expect(projectConversationChrome(snapshot, formFactor)).toEqual(projectConversationChrome(undefined, formFactor));
  });

  checkAllReleased(
    [
      "core/composer.actions",
      "core/composer.status-bar",
      "core/composer.draft-tools",
      "core/composer.trailing-actions",
      "core/composer.attachments-menu",
    ],
    ({ formFactor, snapshot }) => {
      const scenes: readonly ComposerScene[] = ["agent", "assistant", "standalone"];
      for (const scene of scenes) {
        const fromResolved = resolveComposerLayout(snapshot, formFactor, scene);
        const fromUndef = resolveComposerLayout(undefined, formFactor, scene);
        expect(fromResolved, `composer scene=${scene}`).toEqual(fromUndef);
      }
    },
  );

  checkAllReleased(["core/message.footer", "core/message.more"], ({ formFactor, snapshot }) => {
    const fromResolved = resolveMessageFooterPlacements(snapshot, formFactor);
    const fromUndef = resolveMessageFooterPlacements(undefined, formFactor);
    expect({
      visibility: fromResolved.visibility,
      order: fromResolved.order,
      pinned: fromResolved.pinned,
      more: fromResolved.more,
      turnUsageVariant: fromResolved.turnUsageVariant,
    }).toEqual({
      visibility: fromUndef.visibility,
      order: fromUndef.order,
      pinned: fromUndef.pinned,
      more: fromUndef.more,
      turnUsageVariant: fromUndef.turnUsageVariant,
    });
    const moreIds = Object.keys(messageMorePlacementBinding.entries) as Array<keyof typeof messageMorePlacementBinding.entries>;
    for (const mount of MESSAGE_MORE_MOUNTS) {
      for (const id of moreIds) {
        expect(messageMoreVisibility(fromResolved, id, mount), `mount=${mount} id=${id}`).toBe(
          messageMoreVisibility(fromUndef, id, mount),
        );
      }
    }
  });

  checkAllReleased("core/message.process-blocks", ({ formFactor, snapshot }) => {
    expect(projectMessageProcessBlocks(snapshot, formFactor)).toEqual(projectMessageProcessBlocks(undefined, formFactor));
    expect(projectBackgroundActivityFolded(snapshot, formFactor)).toEqual(projectBackgroundActivityFolded(undefined, formFactor));
  });

  checkAllReleased("core/message.selection-toolbar", ({ formFactor, snapshot }) => {
    expect(resolveSelectionToolbarPlacements(snapshot, formFactor)).toEqual(resolveSelectionToolbarPlacements(undefined, formFactor));
  });

  checkAllReleased("core/navigation.mobile-tab-bar", ({ snapshot }) => {
    for (const hasExternal of [false, true]) {
      for (const legacyMessagesHome of [false, true]) {
        expect(
          projectMobileTabBar(snapshot, { hasExternal, legacyMessagesHome }),
          `hasExternal=${hasExternal} legacyMessagesHome=${legacyMessagesHome}`,
        ).toEqual(projectMobileTabBar(undefined, { hasExternal, legacyMessagesHome }));
      }
    }
  });

  checkAllReleased("core/agents.history-actions", ({ formFactor, snapshot }) => {
    expect(projectAgentsHistory(snapshot, formFactor)).toEqual(projectAgentsHistory(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-header", ({ formFactor, snapshot }) => {
    expect(projectSidebarHeader(snapshot, formFactor)).toEqual(projectSidebarHeader(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-conversations", ({ formFactor, snapshot }) => {
    // Catalog declares limit=5 (RECENT_DEFAULT) while DEFAULT_SIDEBAR_CONVERSATIONS leaves raw limit undefined
    // and sets recentLimit=5. Every runtime consumer reads recentLimit (or `limit ?? RECENT_DEFAULT` in
    // display-placement-edits.ts), so compare effective count alongside all other projected fields.
    const fromResolved = projectSidebarConversations(snapshot, formFactor);
    const fromUndef = projectSidebarConversations(undefined, formFactor);
    expect(fromResolved.limit).toBe(RECENT_DEFAULT);
    expect(fromUndef.limit).toBeUndefined();
    expect({ ...fromResolved, limit: fromResolved.limit ?? RECENT_DEFAULT }).toEqual({
      ...fromUndef,
      limit: fromUndef.limit ?? RECENT_DEFAULT,
    });
  });

  checkAllReleased("core/navigation.sidebar-agents", ({ formFactor, snapshot }) => {
    expect(projectSidebarAgents(snapshot, formFactor)).toEqual(projectSidebarAgents(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-footer", ({ formFactor, snapshot }) => {
    expect(projectSidebarFooter(snapshot, formFactor)).toEqual(projectSidebarFooter(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-conversation-menu", ({ formFactor, snapshot }) => {
    expect(resolveSidebarConversationMenuPlacements(snapshot, formFactor)).toEqual(
      resolveSidebarConversationMenuPlacements(undefined, formFactor),
    );
  });

  checkAllReleased("core/navigation.sidebar-hover-card", ({ formFactor, snapshot }) => {
    expect(projectSidebarHoverCard(snapshot, formFactor)).toEqual(projectSidebarHoverCard(undefined, formFactor));
  });

  // secondary regions
  for (const [regionId, projector] of SECONDARY_PROJECTORS) {
    checkAllReleased(regionId, ({ formFactor, snapshot }) => {
      expect(projector(snapshot, formFactor)).toEqual(projector(undefined, formFactor));
    });
  }

  it("covers every region in WEB_UI_PLACEMENTS_RELEASED for all-released resolved parity", () => {
    const catalogRegions = Object.keys(WEB_UI_PLACEMENTS_RELEASED).sort();
    const uncovered = catalogRegions.filter((id) => !RESOLVED_COVERED_REGIONS.has(id));
    expect(uncovered).toEqual([]);
    expect(RESOLVED_COVERED_REGIONS.size).toBe(catalogRegions.length);
  });
});

describe("Fresh-install real default response (UpgradeBaseline) with resolved vs without resolved across all regions × regular/compact", () => {
  const FRESH_COVERED_REGIONS = new Set<string>();

  /**
   * Mirrors `uiplacementscatalog.UpgradeBaseline()` (#42226): on a fresh install with no user edits,
   * `core/conversation.tasks` in `core/conversation.header` is adopted in `layout.baseline` (pinned on
   * regular, more on compact) and arrives with `source: "adopted"` in `resolved`, while every other
   * entry across all regions has `source: "released"`.
   */
  function makeFreshInstallPair(scope: WebScope, includeEffective: boolean): {
    withResolved: PublicPlacements;
    withoutResolved: PublicPlacements;
  } {
    const headerBucketGlobal: UIPlacementBucket = {
      scope: uIPlacementScope("global"),
      region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION),
      entries: [
        {
          id: uIPlacementID(CONVERSATION_TASKS),
          binding: { hosts: ["web"] },
          visibility: "pinned",
        },
      ],
    };
    const headerBucketCompact: UIPlacementBucket = {
      scope: uIPlacementScope("compact"),
      region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION),
      entries: [
        {
          id: uIPlacementID(CONVERSATION_TASKS),
          visibility: "more",
        },
      ],
    };
    const effectiveBuckets: UIPlacementBucket[] = [
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION),
        entries: [
          {
            id: uIPlacementID(CONVERSATION_TASKS),
            binding: { hosts: ["web"] },
            visibility: "pinned",
          },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION),
        entries: [
          {
            id: uIPlacementID(CONVERSATION_TASKS),
            binding: { hosts: ["web"] },
            visibility: "more",
          },
        ],
      },
    ];
    const resolved = buildAllReleasedRegions(scope).map((region) => {
      if (region.region_id !== CONVERSATION_HEADER_REGION) return region;
      return {
        ...region,
        entries: region.entries.map((entry) =>
          entry.id === CONVERSATION_TASKS ? { ...entry, source: "adopted" as const } : entry,
        ),
      };
    });
    const base: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") },
        revision: uIPlacementRevision("initial"),
        baseline: [headerBucketGlobal, headerBucketCompact],
        overrides: [],
      },
      recommendation: {
        digest: "rec-fresh-install",
        baseline: [headerBucketGlobal, headerBucketCompact],
      },
      ...(includeEffective ? { effective: effectiveBuckets } : {}),
    };
    return {
      withoutResolved: base,
      withResolved: { ...base, resolved },
    };
  }

  function checkFreshInstall(
    regionIds: string | readonly string[],
    verify: (params: {
      scope: WebScope;
      formFactor: UIPlacementFormFactor;
      withResolved: PublicPlacements;
      withoutResolved: PublicPlacements;
    }) => void,
  ): void {
    const ids = typeof regionIds === "string" ? [regionIds] : regionIds;
    for (const id of ids) FRESH_COVERED_REGIONS.add(id);
    const label = ids.join(" + ");
    it.each(FORM_FACTORS)(`fresh-install resolved matches local resolution for ${label} ($scope)`, ({ scope, formFactor }) => {
      for (const includeEffective of [true, false]) {
        const { withResolved, withoutResolved } = makeFreshInstallPair(scope, includeEffective);
        verify({ scope, formFactor, withResolved, withoutResolved });
      }
    });
  }

  checkFreshInstall(CONVERSATION_HEADER_REGION, ({ formFactor, withResolved, withoutResolved }) => {
    const logicalWidth = formFactor === "compact" ? 390 : 1024;
    const allHeaderIds = Object.keys(conversationHeaderPlacementBinding.entries) as ConversationHeaderEntryID[];
    const offered = allHeaderIds.map((id) => ({ id, onSelect: () => {} }));

    const projResolved = projectConversationHeaderPlacements(
      withResolved.layout,
      withResolved.recommendation,
      withResolved.effective,
      withResolved.resolved,
    );
    const projLocal = projectConversationHeaderPlacements(
      withoutResolved.layout,
      withoutResolved.recommendation,
      withoutResolved.effective,
      undefined,
    );

    // Projection entries, limit, and fixed slots match verbatim; tasks is the sole adopted entry.
    expect(projResolved[formFactor].entries).toEqual(projLocal[formFactor].entries);
    expect(projResolved[formFactor].entries.map((e) => e.id)).toEqual([CONVERSATION_TASKS]);
    expect(projResolved[formFactor].limit).toBe(projLocal[formFactor].limit);
    expect(projResolved[formFactor].fixed).toEqual(projLocal[formFactor].fixed);

    // Resolved toolbar, More overflow, capacity, and hidden sets match verbatim (and match placements=undefined).
    const fromResolved = resolveConversationHeaderPlacements(logicalWidth, offered, projResolved);
    const fromLocal = resolveConversationHeaderPlacements(logicalWidth, offered, projLocal);
    const fromUndef = resolveConversationHeaderPlacements(logicalWidth, offered, undefined);
    for (const baseline of [fromLocal, fromUndef]) {
      expect(fromResolved.compact).toBe(baseline.compact);
      expect(fromResolved.toolbar.map((a) => ({ key: a.key, variant: a.variant }))).toEqual(
        baseline.toolbar.map((a) => ({ key: a.key, variant: a.variant })),
      );
      expect(fromResolved.overflow.map((a) => a.key)).toEqual(baseline.overflow.map((a) => a.key));
      expect([...fromResolved.overflowIds]).toEqual([...baseline.overflowIds]);
      expect([...fromResolved.hiddenIds]).toEqual([...baseline.hiddenIds]);
    }

    expect(
      projectConversationTasks(
        withResolved.layout,
        withResolved.recommendation,
        withResolved.effective,
        withResolved.resolved,
      )[formFactor],
    ).toBe(
      projectConversationTasks(
        withoutResolved.layout,
        withoutResolved.recommendation,
        withoutResolved.effective,
        undefined,
      )[formFactor],
    );

    // Direct shared-resolver live/adopted check: adopting core/conversation.tasks yields identical live & adopted state.
    const bundledOrder: ConversationHeaderEntryID[] = [
      ...allHeaderIds.slice(1, 5),
      allHeaderIds[0]!,
      ...allHeaderIds.slice(5),
    ];
    const spec = releasedConversationHeaderSpec(
      bundledOrder,
      (id, factor) => {
        const gen = generatedRegion(CONVERSATION_HEADER_REGION, factor === "compact" ? "web:compact" : "web:regular");
        return gen.entries.find((e) => e.id === id)?.visibility ?? "more";
      },
      formFactor,
    );
    const appliedResolved = resolveRegionPlacements(withResolved, formFactor, spec);
    const appliedLocal = resolveRegionPlacements(withoutResolved, formFactor, spec);
    expect(appliedResolved.live).toBe(appliedLocal.live);
    expect([...appliedResolved.adopted]).toEqual([...appliedLocal.adopted]);
    expect(appliedResolved.pinned).toEqual(appliedLocal.pinned);
    expect(appliedResolved.more).toEqual(appliedLocal.more);
    expect(appliedResolved.hidden).toEqual(appliedLocal.hidden);
  });

  checkFreshInstall("core/conversation.header-actions", ({ formFactor, withResolved, withoutResolved }) => {
    expect(fixedChatKeys([], headerActionsPlacementBinding, withResolved.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerActionsPlacementBinding, undefined, formFactor),
    );
    expect(withoutResolved.layout.baseline.length).toBeGreaterThan(0);
  });

  checkFreshInstall("core/conversation.header-overflow", ({ formFactor, withResolved }) => {
    expect(fixedChatKeys([], headerOverflowPlacementBinding, withResolved.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerOverflowPlacementBinding, undefined, formFactor),
    );
  });

  checkFreshInstall("core/conversation.chrome", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectConversationChrome(withResolved, formFactor)).toEqual(projectConversationChrome(withoutResolved, formFactor));
  });

  checkFreshInstall(
    [
      "core/composer.actions",
      "core/composer.status-bar",
      "core/composer.draft-tools",
      "core/composer.trailing-actions",
      "core/composer.attachments-menu",
    ],
    ({ formFactor, withResolved, withoutResolved }) => {
      for (const scene of ["agent", "assistant", "standalone"] as const) {
        expect(resolveComposerLayout(withResolved, formFactor, scene), `scene=${scene}`).toEqual(
          resolveComposerLayout(withoutResolved, formFactor, scene),
        );
      }
    },
  );

  checkFreshInstall(["core/message.footer", "core/message.more"], ({ formFactor, withResolved, withoutResolved }) => {
    const a = resolveMessageFooterPlacements(withResolved, formFactor);
    const b = resolveMessageFooterPlacements(withoutResolved, formFactor);
    expect({
      visibility: a.visibility,
      order: a.order,
      pinned: a.pinned,
      more: a.more,
      turnUsageVariant: a.turnUsageVariant,
    }).toEqual({
      visibility: b.visibility,
      order: b.order,
      pinned: b.pinned,
      more: b.more,
      turnUsageVariant: b.turnUsageVariant,
    });
    const moreIds = Object.keys(messageMorePlacementBinding.entries) as Array<keyof typeof messageMorePlacementBinding.entries>;
    for (const mount of MESSAGE_MORE_MOUNTS) {
      for (const id of moreIds) {
        expect(messageMoreVisibility(a, id, mount)).toBe(messageMoreVisibility(b, id, mount));
      }
    }
  });

  checkFreshInstall("core/message.process-blocks", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectMessageProcessBlocks(withResolved, formFactor)).toEqual(projectMessageProcessBlocks(withoutResolved, formFactor));
    expect(projectBackgroundActivityFolded(withResolved, formFactor)).toEqual(projectBackgroundActivityFolded(withoutResolved, formFactor));
  });

  checkFreshInstall("core/message.selection-toolbar", ({ formFactor, withResolved, withoutResolved }) => {
    expect(resolveSelectionToolbarPlacements(withResolved, formFactor)).toEqual(
      resolveSelectionToolbarPlacements(withoutResolved, formFactor),
    );
  });

  checkFreshInstall("core/navigation.mobile-tab-bar", ({ withResolved, withoutResolved }) => {
    for (const hasExternal of [false, true]) {
      for (const legacyMessagesHome of [false, true]) {
        expect(projectMobileTabBar(withResolved, { hasExternal, legacyMessagesHome })).toEqual(
          projectMobileTabBar(withoutResolved, { hasExternal, legacyMessagesHome }),
        );
      }
    }
  });

  checkFreshInstall("core/agents.history-actions", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectAgentsHistory(withResolved, formFactor)).toEqual(projectAgentsHistory(withoutResolved, formFactor));
  });

  checkFreshInstall("core/navigation.sidebar-header", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectSidebarHeader(withResolved, formFactor)).toEqual(projectSidebarHeader(withoutResolved, formFactor));
  });

  checkFreshInstall("core/navigation.sidebar-conversations", ({ formFactor, withResolved, withoutResolved }) => {
    const a = projectSidebarConversations(withResolved, formFactor);
    const b = projectSidebarConversations(withoutResolved, formFactor);
    expect({ ...a, limit: a.limit ?? RECENT_DEFAULT }).toEqual({ ...b, limit: b.limit ?? RECENT_DEFAULT });
  });

  checkFreshInstall("core/navigation.sidebar-agents", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectSidebarAgents(withResolved, formFactor)).toEqual(projectSidebarAgents(withoutResolved, formFactor));
  });

  checkFreshInstall("core/navigation.sidebar-footer", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectSidebarFooter(withResolved, formFactor)).toEqual(projectSidebarFooter(withoutResolved, formFactor));
  });

  checkFreshInstall("core/navigation.sidebar-conversation-menu", ({ formFactor, withResolved, withoutResolved }) => {
    expect(resolveSidebarConversationMenuPlacements(withResolved, formFactor)).toEqual(
      resolveSidebarConversationMenuPlacements(withoutResolved, formFactor),
    );
  });

  checkFreshInstall("core/navigation.sidebar-hover-card", ({ formFactor, withResolved, withoutResolved }) => {
    expect(projectSidebarHoverCard(withResolved, formFactor)).toEqual(projectSidebarHoverCard(withoutResolved, formFactor));
  });

  for (const [regionId, projector] of SECONDARY_PROJECTORS) {
    checkFreshInstall(regionId, ({ formFactor, withResolved, withoutResolved }) => {
      expect(projector(withResolved, formFactor)).toEqual(projector(withoutResolved, formFactor));
    });
  }

  it("covers every region in WEB_UI_PLACEMENTS_RELEASED for fresh-install resolved parity", () => {
    const catalogRegions = Object.keys(WEB_UI_PLACEMENTS_RELEASED).sort();
    const uncovered = catalogRegions.filter((id) => !FRESH_COVERED_REGIONS.has(id));
    expect(uncovered).toEqual([]);
    expect(FRESH_COVERED_REGIONS.size).toBe(catalogRegions.length);
  });
});

describe("Differential parity (fixed-seed random edits, released + recommended orders): server resolved path vs local layout path", () => {
  const SEED = 0x51a7c0de;
  const ITERATIONS = 40;
  const VISIBILITIES: readonly UIPlacementVisibility[] = ["pinned", "more", "hidden"];
  const OWNER = { kind: "hub_public" as const, hub_scope: "default", manager_id: uIPlacementManagerID("assistant") };

  function mulberry32(seed: number): () => number {
    let state = seed >>> 0;
    return () => {
      state = (state + 0x6d2b79f5) >>> 0;
      let t = Math.imul(state ^ (state >>> 15), 1 | state);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  function pick<T>(rng: () => number, items: readonly T[]): T {
    return items[Math.floor(rng() * items.length)]!;
  }

  function shuffle<T>(rng: () => number, items: readonly T[]): T[] {
    const out = [...items];
    for (let i = out.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1));
      [out[i], out[j]] = [out[j]!, out[i]!];
    }
    return out;
  }

  /** Exact port of Go `uiplacements.permute` (server/internal/assistant/uiplacements/view.go). */
  function serverPermute<T extends { readonly id: string }>(entries: T[], order: readonly string[] | undefined): void {
    if (!order?.length) return;
    const byId = new Map(entries.map((e) => [e.id, e]));
    const ranked = new Set<string>();
    const ordered: T[] = [];
    for (const id of order) {
      const entry = byId.get(id);
      if (entry && !ranked.has(id)) {
        ranked.add(id);
        ordered.push(entry);
      }
    }
    let next = 0;
    for (let i = 0; i < entries.length; i++) {
      if (ranked.has(entries[i]!.id)) entries[i] = ordered[next++]!;
    }
  }

  /**
   * Computes server `effective` and server `resolved` directly from `(layout, recommendation, scope)`
   * using the Go `uiplacements.Project` (`combine` + `permute`) and Design §5.3 resolved algorithm,
   * without calling any client projector.
   */
  function computeServerRegion(opts: {
    layout: PublicPlacements["layout"];
    recommendation: PublicPlacements["recommendation"];
    scope: WebScope;
    regionId: string;
    orderGroups?: readonly (readonly string[])[];
    /** Optional extra released catalog entries (e.g. unified composer status entries merged into composer.actions). */
    extraReleasedRegionId?: string;
  }): { effectiveBucket?: UIPlacementBucket; resolvedRegion: UIPlacementResolvedBucket } {
    const layers = scopeLayers(uIPlacementScope(opts.scope));
    const matchLayers = (buckets: readonly UIPlacementBucket[]) => {
      const out: UIPlacementBucket[] = [];
      for (const layerScope of layers) {
        for (const b of buckets) {
          if (b.region_id === opts.regionId && b.scope === layerScope) out.push(b);
        }
      }
      return out;
    };

    const baseLayers = matchLayers(opts.layout.baseline);
    const ovrLayers = matchLayers(opts.layout.overrides);
    const allLayers = [...baseLayers, ...ovrLayers];
    const recLayers = matchLayers(opts.recommendation.baseline);

    const activeWebIds = new Set<string>();
    for (const b of recLayers) {
      for (const e of b.entries ?? []) {
        if (e.binding?.hosts.includes("web")) activeWebIds.add(e.id);
      }
    }

    const overriddenIds = new Set<string>();
    for (const b of ovrLayers) {
      for (const e of b.entries ?? []) {
        if (e.visibility !== undefined || e.slot !== undefined || e.variant !== undefined) {
          overriddenIds.add(e.id);
        }
      }
    }

    interface CombinedEntry {
      id: string;
      hosts?: readonly string[];
      visibility?: UIPlacementVisibility;
      slot?: string;
      variant?: string;
    }
    const combined: CombinedEntry[] = [];
    const indexById = new Map<string, number>();
    let effLimit: number | undefined;
    let effVariant: UIPlacementBucket["variant"];
    let effIndent: UIPlacementBucket["indent"];

    for (const layer of allLayers) {
      for (const e of layer.entries ?? []) {
        let idx = indexById.get(e.id);
        if (idx === undefined) {
          idx = combined.length;
          indexById.set(e.id, idx);
          combined.push({ id: e.id });
        }
        const cur = combined[idx]!;
        if (e.binding?.hosts) cur.hosts = [...e.binding.hosts];
        if (e.visibility !== undefined) cur.visibility = e.visibility;
        if (e.slot !== undefined) cur.slot = e.slot;
        if (e.variant !== undefined) cur.variant = e.variant;
      }
      if (layer.limit !== undefined) effLimit = layer.limit;
      if (layer.variant !== undefined) effVariant = layer.variant;
      if (layer.indent !== undefined) effIndent = { ...effIndent, ...layer.indent };
    }
    for (const layer of allLayers) {
      for (const id of layer.order ?? []) {
        if (!indexById.has(id)) {
          indexById.set(id, combined.length);
          combined.push({ id });
        }
      }
    }
    for (const layer of allLayers) {
      serverPermute(combined, layer.order);
    }

    const effectiveEntries: CombinedEntry[] = combined.filter(
      (e) => e.visibility !== undefined && Boolean(e.hosts?.includes("web")) && activeWebIds.has(e.id),
    );
    const effectiveBucket: UIPlacementBucket | undefined = allLayers.length
      ? {
          scope: uIPlacementScope(opts.scope),
          region_id: uIPlacementRegionID(opts.regionId),
          entries: effectiveEntries.map((e) => ({
            id: uIPlacementID(e.id),
            binding: { hosts: ["web"] },
            visibility: e.visibility!,
            ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
            ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
          })),
          ...(effLimit !== undefined ? { limit: effLimit } : {}),
          ...(effVariant !== undefined ? { variant: effVariant } : {}),
          ...(effIndent !== undefined ? { indent: effIndent } : {}),
        }
      : undefined;

    const gen = generatedRegion(opts.regionId, opts.scope);
    const extraGen = opts.extraReleasedRegionId ? generatedRegion(opts.extraReleasedRegionId, opts.scope) : undefined;
    // As the hub joins them: a status entry released at the left of the input row follows the controls there.
    const docked = (extraGen?.entries ?? []).filter((e) => e.slot === "in-composer-left");
    const leading = gen.entries.findIndex((e) => e.slot !== "in-composer-left");
    const releasedEntries = extraGen
      ? [...extraGen.entries.filter((e) => !docked.includes(e)), ...gen.entries.slice(0, leading), ...docked, ...gen.entries.slice(leading)]
      : [...gen.entries];
    const releasedIds = releasedEntries.map((e) => e.id);
    const relById = new Map(releasedEntries.map((e) => [e.id, e]));
    const effById = new Map(effectiveEntries.map((e) => [e.id, e]));

    // Permute only occupied slots of effective entries on top of the catalog released order.
    let resolvedOrder: string[];
    if (opts.orderGroups?.length) {
      resolvedOrder = [...releasedIds];
      for (const group of opts.orderGroups) {
        const groupSet = new Set(group);
        const slots: number[] = [];
        for (let i = 0; i < resolvedOrder.length; i++) {
          if (groupSet.has(resolvedOrder[i]!)) slots.push(i);
        }
        const permuted = orderPlacementGroup(group, effById);
        for (let k = 0; k < slots.length && k < permuted.length; k++) {
          resolvedOrder[slots[k]!] = permuted[k]!;
        }
      }
    } else {
      resolvedOrder = orderPlacementGroup(releasedIds, effById);
    }

    const resolvedEntries: UIPlacementResolvedEntry[] = resolvedOrder.map((id) => {
      const eff = effById.get(id);
      const rel = relById.get(id)!;
      if (eff) {
        return {
          id: uIPlacementID(id),
          visibility: eff.visibility!,
          ...(eff.slot !== undefined ? { slot: uIPlacementSlotID(eff.slot) } : {}),
          ...(eff.variant !== undefined ? { variant: uIPlacementEntryVariantID(eff.variant) } : {}),
          source: overriddenIds.has(id) ? ("override" as const) : ("adopted" as const),
        };
      }
      return {
        id: uIPlacementID(id),
        visibility: rel.visibility,
        ...(rel.slot !== undefined ? { slot: uIPlacementSlotID(rel.slot) } : {}),
        ...(rel.variant !== undefined ? { variant: uIPlacementEntryVariantID(rel.variant) } : {}),
        source: "released" as const,
      };
    });

    const resolvedRegion: UIPlacementResolvedBucket = {
      scope: uIPlacementScope(opts.scope),
      region_id: uIPlacementRegionID(opts.regionId),
      count_rule: gen.count_rule,
      ...(effLimit !== undefined ? { limit: effLimit } : gen.limit !== undefined ? { limit: gen.limit } : {}),
      ...(effVariant !== undefined
        ? { variant: effVariant }
        : gen.variant !== undefined
          ? { variant: uIPlacementVariantID(gen.variant) }
          : {}),
      ...(effIndent !== undefined ? { indent: effIndent } : {}),
      entries: resolvedEntries,
    };

    return { effectiveBucket, resolvedRegion };
  }

  /**
   * Builds a `(localSnap, serverSnap)` pair from `(baselineEntries, overrideEntries, order, limit, variant)`
   * supporting BOTH `released` and `recommended` baseline/partial-adoption orders.
   * `serverSnap` is the real Hub shape (`{ ...localSnap, resolved }`) computed by `computeServerRegion`.
   */
  function buildRegionPair(opts: {
    regionId: string;
    scope: WebScope;
    orderSource: "released" | "recommended";
    recommendedOrder?: readonly string[];
    baselineEntries?: ReadonlyArray<{
      id: string;
      visibility: UIPlacementVisibility;
      slot?: string;
      variant?: string;
    }>;
    overrideEntries?: ReadonlyArray<{
      id: string;
      visibility: UIPlacementVisibility;
      slot?: string;
      variant?: string;
    }>;
    customOrder?: readonly string[];
    orderGroups?: readonly (readonly string[])[];
    limit?: number;
    regionVariant?: string;
    includeEffective?: boolean;
  }): { localSnap: PublicPlacements; serverSnap: PublicPlacements } {
    const gen = generatedRegion(opts.regionId, opts.scope);
    const sourceOrder = opts.orderSource === "recommended" && opts.recommendedOrder
      ? opts.recommendedOrder
      : gen.entries.map((e) => e.id);

    const sortBySource = <T extends { id: string }>(items: readonly T[]): T[] => {
      const map = new Map(items.map((x) => [x.id, x]));
      return sourceOrder.filter((id) => map.has(id)).map((id) => map.get(id)!);
    };

    const toWireEntries = (
      items: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility; slot?: string; variant?: string }>,
    ): UIPlacementEntry[] =>
      items.map((e) => ({
        id: uIPlacementID(e.id),
        binding: { hosts: ["web"] },
        visibility: e.visibility,
        ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
        ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
      }));

    const baselineBuckets: UIPlacementBucket[] = opts.baselineEntries?.length
      ? [
          {
            scope: uIPlacementScope(opts.scope),
            region_id: uIPlacementRegionID(opts.regionId),
            entries: toWireEntries(sortBySource(opts.baselineEntries)),
          },
        ]
      : [];

    const hasOverride = Boolean(
      opts.overrideEntries?.length ||
      opts.customOrder?.length ||
      opts.limit !== undefined ||
      opts.regionVariant !== undefined,
    );
    const overrideBuckets: UIPlacementBucket[] = hasOverride
      ? [
          {
            scope: uIPlacementScope(opts.scope),
            region_id: uIPlacementRegionID(opts.regionId),
            entries: toWireEntries(sortBySource(opts.overrideEntries ?? [])),
            ...(opts.customOrder?.length ? { order: opts.customOrder.map(uIPlacementID) } : {}),
            ...(opts.limit !== undefined ? { limit: opts.limit } : {}),
            ...(opts.regionVariant !== undefined ? { variant: uIPlacementVariantID(opts.regionVariant) } : {}),
          },
        ]
      : [];

    const recOrder = opts.recommendedOrder ?? gen.entries.map((e) => e.id);
    const genById = new Map(gen.entries.map((e) => [e.id, e]));
    const recBucket: UIPlacementBucket = {
      scope: uIPlacementScope(opts.scope),
      region_id: uIPlacementRegionID(opts.regionId),
      entries: recOrder.map((id) => ({
        id: uIPlacementID(id),
        binding: { hosts: ["web"] },
        visibility: genById.get(id)!.visibility,
      })),
    };

    const layout: PublicPlacements["layout"] = {
      owner: OWNER,
      revision: uIPlacementRevision("rev-diff"),
      baseline: baselineBuckets,
      overrides: overrideBuckets,
    };
    const recommendation: PublicPlacements["recommendation"] = {
      digest: "rec-diff",
      baseline: [recBucket],
    };

    const { effectiveBucket, resolvedRegion } = computeServerRegion({
      layout,
      recommendation,
      scope: opts.scope,
      regionId: opts.regionId,
      orderGroups: opts.orderGroups,
    });

    const localSnap: PublicPlacements = {
      layout,
      recommendation,
      ...(opts.includeEffective ? { effective: effectiveBucket ? [effectiveBucket] : [] } : {}),
    };
    const serverSnap: PublicPlacements = {
      ...localSnap,
      resolved: [resolvedRegion],
    };
    return { localSnap, serverSnap };
  }

  function agentsVisibleView(r: ProjectedAgentsDirectory) {
    return {
      live: r.live,
      visibility: r.visibility,
      showSearch: r.showSearch,
      showFilters: r.showFilters,
      groupingVisibility: r.groupingVisibility,
      sortVisibility: r.sortVisibility,
      styleVisibility: r.styleVisibility,
      showNewAgentInline: r.showNewAgentInline,
      showTerminalHistoryInline: r.showTerminalHistoryInline,
      showNewInGroup: r.showNewInGroup,
      showGroupActions: r.showGroupActions,
      addMenuOrder: r.addMenuOrder,
      toolbarOrder: r.toolbarOrder,
      limit: r.limit,
    };
  }

  // 1. core/composer.actions + core/composer.status-bar
  it.each(FORM_FACTORS)(
    "composer.actions + status-bar: all-released real response, status-bar resolved reads, and seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      const actionsGen = generatedRegion(COMPOSER_ACTIONS_REGION, scope);
      const statusGen = generatedRegion(COMPOSER_STATUS_BAR_REGION, scope);

      // (a) Real Hub all-released response (`effective: []` + all-released `resolved`) matches `placements = undefined`.
      const allReleasedRealResponse: PublicPlacements = {
        layout: { owner: OWNER, revision: uIPlacementRevision("rev-1"), baseline: [], overrides: [] },
        recommendation: { digest: "rec-1", baseline: [] },
        effective: [],
        resolved: [
          {
            scope: uIPlacementScope(scope),
            region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
            count_rule: actionsGen.count_rule,
            entries: actionsGen.entries.map((e) => ({
              id: uIPlacementID(e.id),
              visibility: e.visibility,
              ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
              ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
              source: "released" as const,
            })),
          },
          {
            scope: uIPlacementScope(scope),
            region_id: uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION),
            count_rule: statusGen.count_rule,
            entries: statusGen.entries.map((e) => ({
              id: uIPlacementID(e.id),
              visibility: e.visibility,
              ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
              ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
              source: "released" as const,
            })),
          },
        ],
      };
      for (const scene of ["agent", "assistant", "standalone"] as const) {
        expect(resolveComposerLayout(allReleasedRealResponse, formFactor, scene), `real-response scene=${scene}`).toEqual(
          resolveComposerLayout(undefined, formFactor, scene),
        );
      }

      // (b) Editing status-bar in resolvedStatusRegion (while resolvedActionsRegion is all released) must be honored.
      const statusHideSnap: PublicPlacements = {
        ...allReleasedRealResponse,
        resolved: [
          allReleasedRealResponse.resolved![0]!,
          {
            ...allReleasedRealResponse.resolved![1]!,
            entries: allReleasedRealResponse.resolved![1]!.entries.map((e) =>
              e.id === "core/composer.status-workspace"
                ? { ...e, visibility: "hidden" as const, source: "override" as const }
                : e,
            ),
          },
        ],
      };
      const statusHidePlan = resolveComposerLayout(statusHideSnap, formFactor, "agent");
      expect(statusHidePlan.visibility["core/composer.status-workspace"]).toBe("hidden");
      expect(statusHidePlan.bottomBar.some((e) => e.id === "core/composer.status-workspace")).toBe(false);

      // (c) Fixed-seed random edits covering both separate-region (`released`) and unified `joinComposer` (`recommended`) layouts.
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0x111 : 0x222));
      const actionIds = actionsGen.entries.map((e) => e.id);
      const statusIds = statusGen.entries.map((e) => e.id);
      const actionSlots = [undefined, "in-composer-left", "in-composer-right", "bottom-bar"] as const;
      const meterVariants = [undefined, "bar", "ring", "percent"] as const;

      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 5; // 0: action vis, 1: status vis, 2: order, 3: limit-only / limit+edits, 4: combined
        const editActions = mode !== 1;
        const editStatus = mode === 1 || mode === 4 || (mode === 2 && rng() < 0.5);

        const pickedActions = editActions && mode !== 3
          ? shuffle(rng, actionIds).slice(0, 1 + Math.floor(rng() * 4))
          : mode === 3 && rng() < 0.5
            ? shuffle(rng, actionIds).slice(0, 2)
            : [];
        const pickedStatus = editStatus
          ? shuffle(rng, statusIds).slice(0, 1 + Math.floor(rng() * 2))
          : [];

        const editedActions = pickedActions.map((id) => ({
          id,
          visibility: pick(rng, VISIBILITIES),
          slot: mode === 4 && rng() < 0.5 ? pick(rng, actionSlots) : undefined,
          variant: id === "core/composer.context-meter" && mode === 4 ? pick(rng, meterVariants) : undefined,
        }));
        const editedStatus: Array<{
          id: string;
          visibility: UIPlacementVisibility;
          slot?: string;
          variant?: string;
        }> = pickedStatus.map((id) => ({
          id,
          visibility: pick(rng, VISIBILITIES),
          slot: mode === 4 && rng() < 0.5 ? pick(rng, actionSlots) : undefined,
        }));

        const actionOrder = mode === 2 || mode === 4 ? shuffle(rng, pickedActions) : undefined;
        const limit = mode === 3 || (mode === 4 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4]) : undefined;

        if (pickedStatus.length > 0) {
          // The hub sends one list as soon as a status entry is accepted. Unified `joinComposer` shape: status + action entries merged in `core/composer.actions`.
          const recEntries = [...statusGen.entries, ...actionsGen.entries].map((e) => ({
            id: uIPlacementID(e.id),
            binding: { hosts: ["web"] },
            visibility: e.visibility,
          }));
          const mergedEdits = [...editedStatus, ...editedActions];
          const mergedOrder = mode === 2 || mode === 4 ? shuffle(rng, mergedEdits.map((e) => e.id)) : undefined;
          const layout: PublicPlacements["layout"] = {
            owner: OWNER,
            revision: uIPlacementRevision("rev-composer-unified"),
            baseline: [
              {
                scope: uIPlacementScope(scope),
                region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
                entries: mergedEdits.map((e) => ({
                  id: uIPlacementID(e.id),
                  binding: { hosts: ["web"] },
                  visibility: e.visibility,
                  ...(e.slot !== undefined ? { slot: uIPlacementSlotID(e.slot) } : {}),
                  ...(e.variant !== undefined ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
                })),
              },
            ],
            overrides: mergedOrder?.length || limit !== undefined
              ? [
                  {
                    scope: uIPlacementScope(scope),
                    region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
                    entries: [],
                    ...(mergedOrder?.length ? { order: mergedOrder.map(uIPlacementID) } : {}),
                    ...(limit !== undefined ? { limit } : {}),
                  },
                ]
              : [],
          };
          const recommendation: PublicPlacements["recommendation"] = {
            digest: "rec-composer-unified",
            baseline: [{ scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION), entries: recEntries }],
          };
          const { effectiveBucket, resolvedRegion } = computeServerRegion({
            layout,
            recommendation,
            scope,
            regionId: COMPOSER_ACTIONS_REGION,
            extraReleasedRegionId: COMPOSER_STATUS_BAR_REGION,
          });
          const localSnap: PublicPlacements = {
            layout,
            recommendation,
            effective: effectiveBucket ? [effectiveBucket] : [],
          };
          const serverSnap: PublicPlacements = {
            ...localSnap,
            resolved: [resolvedRegion],
          };
          for (const scene of ["agent", "assistant", "standalone"] as const) {
            expect(resolveComposerLayout(serverSnap, formFactor, scene), `unified iter=${i} mode=${mode} scene=${scene}`).toEqual(
              resolveComposerLayout(localSnap, formFactor, scene),
            );
          }
        } else {
          // Separate `released` region shape: `core/composer.actions` and `core/composer.status-bar`.
          const useBaseline = i % 2 === 0;
          const actionsPair = buildRegionPair({
            regionId: COMPOSER_ACTIONS_REGION,
            scope,
            orderSource: "released",
            ...(useBaseline ? { baselineEntries: editedActions } : { overrideEntries: editedActions }),
            customOrder: actionOrder,
            limit,
            includeEffective: true,
          });
          const statusPair = buildRegionPair({
            regionId: COMPOSER_STATUS_BAR_REGION,
            scope,
            orderSource: "released",
            includeEffective: true,
          });
          const localSnap: PublicPlacements = {
            layout: {
              owner: OWNER,
              revision: uIPlacementRevision("rev-composer-sep"),
              baseline: [...actionsPair.localSnap.layout.baseline, ...statusPair.localSnap.layout.baseline],
              overrides: [...actionsPair.localSnap.layout.overrides, ...statusPair.localSnap.layout.overrides],
            },
            recommendation: {
              digest: "rec-composer-diff",
              baseline: [...actionsPair.localSnap.recommendation.baseline, ...statusPair.localSnap.recommendation.baseline],
            },
            effective: [...(actionsPair.localSnap.effective ?? []), ...(statusPair.localSnap.effective ?? [])],
          };
          const serverSnap: PublicPlacements = {
            ...localSnap,
            resolved: [...(actionsPair.serverSnap.resolved ?? []), ...(statusPair.serverSnap.resolved ?? [])],
          };
          for (const scene of ["agent", "assistant", "standalone"] as const) {
            expect(resolveComposerLayout(serverSnap, formFactor, scene), `sep iter=${i} mode=${mode} scene=${scene}`).toEqual(
              resolveComposerLayout(localSnap, formFactor, scene),
            );
          }
        }
      }
    },
  );

  // 2. core/navigation.sidebar-header
  it.each(FORM_FACTORS)(
    "sidebar-header: explicit fullscreen hide and seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      const gen = generatedRegion("core/navigation.sidebar-header", scope);
      const allIds = gen.entries.map((e) => e.id);

      // Explicit hide of fullscreen hides it in menu, while all-released keeps it visible.
      const explicitHide = buildRegionPair({
        regionId: "core/navigation.sidebar-header",
        scope,
        orderSource: "released",
        overrideEntries: [{ id: NAV_FULLSCREEN, visibility: "hidden" }],
      });
      expect(projectSidebarHeader(explicitHide.serverSnap, formFactor).showFullscreenInMenu).toBe(false);
      expect(projectSidebarHeader(explicitHide.serverSnap, formFactor)).toEqual(
        projectSidebarHeader(explicitHide.localSnap, formFactor),
      );

      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0x333 : 0x444));
      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4; // 0: vis, 1: order, 2: limit, 3: combined
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * allIds.length));
        const edited = picked.map((id) => ({
          id,
          visibility: pick(rng, VISIBILITIES),
          variant: rng() < 0.5 ? pick(rng, ["icon", "icon-label"]) : undefined,
        }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 3, 4]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/navigation.sidebar-header",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(projectSidebarHeader(serverSnap, formFactor), `iter=${i} mode=${mode} src=${orderSource}`).toEqual(
          projectSidebarHeader(localSnap, formFactor),
        );
      }
    },
  );

  // 3. core/navigation.sidebar-conversations
  it.each(FORM_FACTORS)(
    "sidebar-conversations: seeded differential parity across released & recommended on visibility, order, variant, and effective count ($scope)",
    ({ scope, formFactor }) => {
      const gen = generatedRegion("core/navigation.sidebar-conversations", scope);
      const allIds = gen.entries.map((e) => e.id);
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0x555 : 0x666));

      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 3, 5, 10]) : undefined;
        const regionVariant = mode === 3 && rng() < 0.5 ? pick(rng, ["default", "compact", "three-column"]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/navigation.sidebar-conversations",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          orderGroups: releasedSidebarConversationsSpec().orderGroups,
          limit,
          regionVariant,
        });
        const fromServer = projectSidebarConversations(serverSnap, formFactor);
        const fromLocal = projectSidebarConversations(localSnap, formFactor);
        expect({ ...fromServer, limit: fromServer.limit ?? RECENT_DEFAULT }, `iter=${i} mode=${mode} src=${orderSource}`).toEqual({
          ...fromLocal,
          limit: fromLocal.limit ?? RECENT_DEFAULT,
        });
      }
    },
  );

  // 4. core/files.browser-toolbar
  it.each(FORM_FACTORS)(
    "files.browser-toolbar: limit-only live parity (#42361) and seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      const gen = generatedRegion("core/files.browser-toolbar", scope);
      const allIds = gen.entries.map((e) => e.id);

      // Explicit limit-only scenario keeps live=true and spills copy-path to more.
      const limitOnly = buildRegionPair({
        regionId: "core/files.browser-toolbar",
        scope,
        orderSource: "released",
        limit: 1,
      });
      const serverLimitOnly = projectFileBrowserToolbar(limitOnly.serverSnap, formFactor);
      const localLimitOnly = projectFileBrowserToolbar(limitOnly.localSnap, formFactor);
      expect(serverLimitOnly.live).toBe(true);
      expect(serverLimitOnly.pinned).toEqual(["core/files.upload"]);
      expect(serverLimitOnly.more).toContain("core/files.copy-path");
      expect(serverLimitOnly).toEqual(localLimitOnly);

      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0x777 : 0x888));
      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/files.browser-toolbar",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(projectFileBrowserToolbar(serverSnap, formFactor), `iter=${i} mode=${mode} src=${orderSource}`).toEqual(
          projectFileBrowserToolbar(localSnap, formFactor),
        );
      }
    },
  );

  // 5. core/files.workspace-tabs
  it.each(FORM_FACTORS)(
    "files.workspace-tabs: drops unused live field and matches seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      expect("live" in projectWorkspaceTabs(undefined, formFactor)).toBe(false);
      const gen = generatedRegion("core/files.workspace-tabs", scope);
      const allIds = gen.entries.map((e) => e.id);
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0x999 : 0xaaa));

      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/files.workspace-tabs",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(projectWorkspaceTabs(serverSnap, formFactor), `iter=${i} mode=${mode} src=${orderSource}`).toEqual(
          projectWorkspaceTabs(localSnap, formFactor),
        );
      }
    },
  );

  // 6. core/terminal.history-and-pane-actions
  it.each(FORM_FACTORS)(
    "terminal.history-and-pane-actions: drops unused live field and matches seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      expect("live" in projectTerminalActions(undefined, formFactor)).toBe(false);
      const gen = generatedRegion("core/terminal.history-and-pane-actions", scope);
      const allIds = gen.entries.map((e) => e.id);
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0xbbb : 0xccc));

      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/terminal.history-and-pane-actions",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(projectTerminalActions(serverSnap, formFactor), `iter=${i} mode=${mode} src=${orderSource}`).toEqual(
          projectTerminalActions(localSnap, formFactor),
        );
      }
    },
  );

  // 7. core/schedules.automation-toolbar
  it.each(FORM_FACTORS)(
    "schedules.automation-toolbar: aligned hidden set and seeded differential parity across released & recommended ($scope)",
    ({ scope, formFactor }) => {
      const gen = generatedRegion("core/schedules.automation-toolbar", scope);
      const allIds = gen.entries.map((e) => e.id);
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0xddd : 0xeee));

      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "released" : "recommended";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, allIds).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4]) : undefined;
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/schedules.automation-toolbar",
          scope,
          orderSource,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, Math.ceil(edited.length / 2)), overrideEntries: edited.slice(Math.ceil(edited.length / 2)) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(projectSchedulesAutomationToolbar(serverSnap, formFactor), `iter=${i} mode=${mode} src=${orderSource}`).toEqual(
          projectSchedulesAutomationToolbar(localSnap, formFactor),
        );
        expect(projectUsageTaskOutcomesRow(serverSnap, formFactor), `task-outcomes iter=${i}`).toEqual(
          projectUsageTaskOutcomesRow(localSnap, formFactor),
        );
      }
    },
  );

  // 8. core/agents.directory-actions: full recommended adoption, partial recommended adoption, limits 0..11, and seeded differential parity
  it.each(FORM_FACTORS)(
    "agents.directory-actions: full/partial recommended baseline, limits 0..11, pre-change user-visible stability, and seeded differential parity ($scope)",
    ({ scope, formFactor }) => {
      const defaults = formFactor === "compact" ? AGENTS_DIRECTORY_COMPACT_DEFAULTS : AGENTS_DIRECTORY_DEFAULTS;
      // Catalog recommended order puts new-agent/new-terminal/shell ahead of terminal-history (unlike released order).
      const nonHistory = AGENTS_DIRECTORY_ENTRY_IDS.filter((id) => id !== AGENTS_DIR_TERMINAL_HISTORY);
      const recommendedOrder: readonly (typeof AGENTS_DIRECTORY_ENTRY_IDS)[number][] = [
        ...nonHistory.slice(0, 8),
        AGENTS_DIR_TERMINAL_HISTORY,
        ...nonHistory.slice(8),
      ];
      const expectedDefaultToolbar = formFactor === "compact"
        ? [AGENTS_DIR_TERMINAL_HISTORY]
        : [AGENTS_DIR_TERMINAL_HISTORY, AGENTS_DIR_NEW_AGENT];
      const expectedDefaultAddMenu = [AGENTS_DIR_NEW_AGENT, AGENTS_DIR_NEW_TERMINAL, AGENTS_DIR_SHELL];

      // (a) Full recommended baseline adoption (recommended order: new-agent, new-terminal, shell, terminal-history; NO custom order override).
      const fullRec = buildRegionPair({
        regionId: "core/agents.directory-actions",
        scope,
        orderSource: "recommended",
        recommendedOrder,
        baselineEntries: recommendedOrder.map((id) => ({ id, visibility: defaults[id] })),
      });
      const fullRecServer = projectAgentsDirectory(fullRec.serverSnap, formFactor);
      const fullRecLocal = projectAgentsDirectory(fullRec.localSnap, formFactor);
      expect(agentsVisibleView(fullRecServer)).toEqual(agentsVisibleView(fullRecLocal));
      // Must keep Terminal History before New Agent (never flip to recommended order without an explicit order override).
      expect(fullRecServer.live).toBe(true);
      expect(fullRecServer.toolbarOrder).toEqual(expectedDefaultToolbar);
      expect(fullRecServer.addMenuOrder).toEqual(expectedDefaultAddMenu);
      expect(fullRecServer.visibility).toEqual(defaults);

      // (b) Partial recommended baseline adoption: specifically {new-terminal, terminal-history} & {shell, terminal-history}
      // must keep `+` menu as [new-agent, new-terminal, shell] and toolbar as default order on BOTH local and server resolved.
      const criticalPartials: ReadonlyArray<readonly (typeof AGENTS_DIRECTORY_ENTRY_IDS)[number][]> = [
        [AGENTS_DIR_NEW_TERMINAL, AGENTS_DIR_TERMINAL_HISTORY],
        [AGENTS_DIR_SHELL, AGENTS_DIR_TERMINAL_HISTORY],
        [AGENTS_DIR_NEW_AGENT, AGENTS_DIR_TERMINAL_HISTORY],
        [AGENTS_DIR_NEW_TERMINAL, AGENTS_DIR_SHELL, AGENTS_DIR_TERMINAL_HISTORY],
      ];
      for (const subset of criticalPartials) {
        for (const orderSource of ["recommended", "released"] as const) {
          const pair = buildRegionPair({
            regionId: "core/agents.directory-actions",
            scope,
            orderSource,
            recommendedOrder,
            baselineEntries: subset.map((id) => ({ id, visibility: defaults[id] })),
          });
          const fromServer = projectAgentsDirectory(pair.serverSnap, formFactor);
          const fromLocal = projectAgentsDirectory(pair.localSnap, formFactor);
          expect(agentsVisibleView(fromServer), `partial=${subset.join(",")} src=${orderSource}`).toEqual(
            agentsVisibleView(fromLocal),
          );
          expect(fromServer.addMenuOrder, `addMenu partial=${subset.join(",")} src=${orderSource}`).toEqual(
            expectedDefaultAddMenu,
          );
          expect(fromServer.toolbarOrder, `toolbar partial=${subset.join(",")} src=${orderSource}`).toEqual(
            expectedDefaultToolbar,
          );
        }
      }

      // (c) Limits 0..11 across limit-only, full recommended adoption, and partial recommended adoption:
      // Terminal History never spills and never spends a cap slot, matching pre-change user-visible behavior (including limit=4 on regular keeping New Agent in toolbar).
      for (let limit = 0; limit <= 11; limit++) {
        const variants = [
          {
            name: "limit-only",
            pair: buildRegionPair({
              regionId: "core/agents.directory-actions",
              scope,
              orderSource: "released",
              recommendedOrder,
              limit,
            }),
          },
          {
            name: "full-recommended",
            pair: buildRegionPair({
              regionId: "core/agents.directory-actions",
              scope,
              orderSource: "recommended",
              recommendedOrder,
              baselineEntries: recommendedOrder.map((id) => ({ id, visibility: defaults[id] })),
              limit,
            }),
          },
          {
            name: "partial-recommended",
            pair: buildRegionPair({
              regionId: "core/agents.directory-actions",
              scope,
              orderSource: "recommended",
              recommendedOrder,
              baselineEntries: [
                { id: AGENTS_DIR_NEW_TERMINAL, visibility: "more" },
                { id: AGENTS_DIR_TERMINAL_HISTORY, visibility: "pinned" },
              ],
              limit,
            }),
          },
        ] as const;

        for (const { name, pair } of variants) {
          const fromServer = projectAgentsDirectory(pair.serverSnap, formFactor);
          const fromLocal = projectAgentsDirectory(pair.localSnap, formFactor);
          expect(agentsVisibleView(fromServer), `${name} limit=${limit}`).toEqual(agentsVisibleView(fromLocal));
          expect(fromServer.live, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.showTerminalHistoryInline, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.visibility[AGENTS_DIR_TERMINAL_HISTORY], `${name} limit=${limit}`).toBe("pinned");
          expect(fromServer.addMenuOrder, `${name} limit=${limit}`).toEqual(expectedDefaultAddMenu);
          // On web:regular, search/filters/grouping are 1..3 and new-agent is 4th (sort waits in the menu, #44011),
          // so limit >= 4 keeps New Agent inline alongside Terminal History; on web:compact, new-agent defaults to more.
          const wantNewAgentInline = formFactor === "regular" && limit >= 4;
          expect(fromServer.showNewAgentInline, `${name} limit=${limit}`).toBe(wantNewAgentInline);
          expect(fromServer.toolbarOrder, `${name} limit=${limit}`).toEqual(
            wantNewAgentInline ? [AGENTS_DIR_TERMINAL_HISTORY, AGENTS_DIR_NEW_AGENT] : [AGENTS_DIR_TERMINAL_HISTORY],
          );
          expect(fromServer.showSearch, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.showFilters, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.showNewInGroup, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.showGroupActions, `${name} limit=${limit}`).toBe(true);
          expect(fromServer.groupingVisibility, `${name} limit=${limit}`).toBe(limit >= 3 ? "pinned" : "more");
          expect(fromServer.sortVisibility, `${name} limit=${limit}`).toBe("more");
          expect(fromServer.styleVisibility, `${name} limit=${limit}`).toBe("more");
        }
      }

      // (d) Fixed-seed randomized edits covering both `recommended` and `released` orders, partial/full adoption, custom order, and limits 0..11.
      const rng = mulberry32(SEED ^ (formFactor === "compact" ? 0xf01 : 0xf02));
      for (let i = 0; i < ITERATIONS; i++) {
        const mode = i % 4;
        const orderSource = i % 2 === 0 ? "recommended" : "released";
        const picked = mode === 2 && rng() < 0.5 ? [] : shuffle(rng, recommendedOrder).slice(0, 1 + Math.floor(rng() * 5));
        const edited = picked.map((id) => ({ id, visibility: pick(rng, VISIBILITIES) }));
        const customOrder = mode === 1 || mode === 3 ? shuffle(rng, picked) : undefined;
        const limit = mode === 2 || (mode === 3 && rng() < 0.5) ? pick(rng, [0, 1, 2, 4, 5, 6, 8, 11]) : undefined;
        const split = Math.ceil(edited.length / 2);
        const { localSnap, serverSnap } = buildRegionPair({
          regionId: "core/agents.directory-actions",
          scope,
          orderSource,
          recommendedOrder,
          ...(orderSource === "recommended"
            ? { baselineEntries: edited.slice(0, split), overrideEntries: edited.slice(split) }
            : { overrideEntries: edited }),
          customOrder,
          limit,
        });
        expect(
          agentsVisibleView(projectAgentsDirectory(serverSnap, formFactor)),
          `iter=${i} mode=${mode} src=${orderSource}`,
        ).toEqual(agentsVisibleView(projectAgentsDirectory(localSnap, formFactor)));
      }
    },
  );
});

describe("Catalog coverage guard", () => {
  it("covers or explicitly skips every region in WEB_UI_PLACEMENTS_RELEASED", () => {
    const catalogRegions = Object.keys(WEB_UI_PLACEMENTS_RELEASED).sort();
    const uncovered = catalogRegions.filter(
      (id) => !COVERED_REGIONS.has(id) && !(id in SKIPPED_CATALOG_REGIONS),
    );
    expect(uncovered).toEqual([]);
    expect(COVERED_REGIONS.size + Object.keys(SKIPPED_CATALOG_REGIONS).length).toBe(catalogRegions.length);
  });
});
