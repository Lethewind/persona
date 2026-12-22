import { existsSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { agentRowMenuPlacementBinding } from "../views/agents/agent-row-menu-placements";
import { agyAccountPlacementBinding } from "../views/chat/agy-account-placements";
import { agentsDirectoryPlacementBinding } from "../views/agents/agents-directory-placements";
import { agentsHistoryPlacementBinding } from "../views/agents/agents-history-placements";
import { routinesAttentionPlacementBinding } from "../views/assistant/routines-attention-placements";
import { schedulesAutomationToolbarPlacementBinding } from "../views/assistant/schedules-automation-placements";
import { taskOutcomesPlacementBinding } from "../views/assistant/task-outcomes-placements";
import { attachmentsMenuPlacementBinding, composerTrailingPlacementBinding, headerActionsPlacementBinding, headerOverflowPlacementBinding } from "../views/chat/fixed-chat-placements";
import { backgroundActivityPlacementBinding } from "../views/chat/background-activity-placements";
import { composerActionsPlacementBinding } from "../views/chat/composer-actions-placements";
import { composerStatusBarPlacementBinding } from "../views/chat/composer-status-bar-placements";
import { checkpointForkPlacementBinding } from "../views/chat/checkpoint-fork-placements";
import { conversationChromePlacementBinding } from "../views/chat/conversation-chrome-placements";
import { conversationHeaderPlacementBinding } from "../views/chat/conversation-header-placements";
import { messageFooterPlacementBinding, messageMorePlacementBinding } from "../views/chat/message-footer-placements";
import { messageProcessBlocksPlacementBinding } from "../views/chat/message-process-blocks-placements";
import { selectionToolbarPlacementBinding } from "../views/chat/selection-toolbar-placements";
import { conversationTaskTrayPlacementBinding } from "../views/assistant/conversation-task-tray-placements";
import { inboxDetailToolbarPlacementBinding } from "../views/inbox/inbox-detail-toolbar-placements";
import { inboxListToolbarPlacementBinding } from "../views/inbox/inbox-list-toolbar-placements";
import { onlineMeetingsPlacementBinding } from "../views/meetings/online-meetings-placements";
import { workspaceNewTabPlacementBinding } from "../views/workspace-new-tab-placements";
import { healthStarterPlacementBinding } from "../views/health-starter-placements";
import { webPreviewToolbarPlacementBinding } from "../views/link/web-preview-toolbar-placements";
import { devicesActionsPlacementBinding } from "../views/machines/devices-actions-placements";
import { messagesWorkspaceToolbarPlacementBinding } from "../views/messages/messages-workspace-placements";
import { meetingAutoJoinPlacementBinding } from "../views/settings/integrations/meeting-auto-join-placements";
import { overviewHeaderPlacementBinding } from "../views/overview-header-placements";
import { mobileTabBarPlacementBinding } from "../views/phone-tab-bar-placements";
import { fileBrowserToolbarPlacementBinding } from "../views/session/files/file-browser-toolbar-placements";
import { filePreviewToolbarPlacementBinding } from "../views/session/files/file-preview-toolbar-placements";
import { workspaceTabsPlacementBinding } from "../views/session/files/workspace-tabs-placements";
import { sidebarConversationMenuPlacementBinding } from "../views/sidebar-conversation-menu-placements";
import { sidebarHoverCardPlacementBinding } from "../views/sidebar-hover-card-placements";
import {
  sidebarAgentsPlacementBinding,
  sidebarConversationsPlacementBinding,
  sidebarFooterPlacementBinding,
  sidebarHeaderPlacementBinding,
} from "../views/sidebar-placements";
import { usagePopoverPlacementBinding } from "../views/usage-popover-placements";
import { projectsSpacesActionsPlacementBinding } from "../views/spaces/spaces-actions-placements";
import { tasksBoardToolbarPlacementBinding } from "../views/tasks/tasks-board-toolbar-placements";
import { tasksDetailToolbarPlacementBinding } from "../views/tasks/tasks-detail-toolbar-placements";
import { terminalActionsPlacementBinding } from "../views/terminal/terminal-actions-placements";
import { workspaceBoardPlacementBinding } from "../views/workspace-board/workspace-board-placements";
import { worktreeActionsPlacementBinding } from "../views/worktree-actions-placements";
import { WEB_UI_PLACEMENT_REGISTRY, type WebUIPlacementRegion } from "./ui-placements-registry";

const repoRoot = new URL("../../../", import.meta.url);
const regions: WebUIPlacementRegion[] = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
const schema = JSON.parse(readFileSync(new URL("../../../schema/wire/ui-placements.schema.json", import.meta.url), "utf8")).$defs;
const regionIDPattern = new RegExp(schema.UIPlacementRegionID.pattern);
const entryIDPattern = new RegExp(schema.UIPlacementID.pattern);
const entryID = (entry: string | { id: string }) => typeof entry === "string" ? entry : entry.id;

// Keep the composition root tied to the declarations the hosts actually consume.
const boundHosts: Readonly<Record<string, { region: string; entries: Readonly<Record<string, unknown>> }>> = {
  "core/agents.directory-actions:web/src/views/AgentsPage.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/AgentChatListControls.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/AgentFilterMenu.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/AgentsAdd.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/AgentsDirectory.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/AgentsView.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/GroupedSessions.tsx": agentsDirectoryPlacementBinding,
  "core/agents.directory-actions:web/src/views/agents/LocalAgentsTab.tsx": agentsDirectoryPlacementBinding,
  "core/agents.history-actions:web/src/views/CompareRuns.tsx": agentsHistoryPlacementBinding,
  "core/agents.history-actions:web/src/views/agents/AgentArchives.tsx": agentsHistoryPlacementBinding,
  "core/agents.history-actions:web/src/views/agents/HistoryBrowser.tsx": agentsHistoryPlacementBinding,
  "core/agents.row-menu:web/src/views/AgentMenus.tsx": agentRowMenuPlacementBinding,
  "core/agents.row-menu:web/src/views/AgentRowMenu.tsx": agentRowMenuPlacementBinding,
  "core/agents.row-menu:web/src/views/agents/LocalAgentsTab.tsx": agentRowMenuPlacementBinding,
  "core/agents.workspace-board-toolbar:web/src/views/WorkspaceBoard.tsx": workspaceBoardPlacementBinding,
  "core/agents.workspace-board-toolbar:web/src/views/workspace-board/BulkControls.tsx": workspaceBoardPlacementBinding,
  "core/agents.worktree-actions:web/src/views/WorktreeActions.tsx": worktreeActionsPlacementBinding,
  "core/model.agy-accounts:web/src/ui/model-panel/AgyAccountStrip.tsx": agyAccountPlacementBinding,
  "core/agents.worktree-actions:web/src/views/WorktreeActionsMenu.tsx": worktreeActionsPlacementBinding,
  "core/composer.actions:web/src/views/shell/chat/Composer.tsx": composerActionsPlacementBinding,
  "core/composer.actions:web/src/views/shell/chat/ComposerPanel.tsx": composerActionsPlacementBinding,
  "core/composer.actions:web/src/views/shell/chat/ComposerPinnedTool.tsx": composerActionsPlacementBinding,
  "core/composer.actions:web/src/views/chat/ContextMeter.tsx": composerActionsPlacementBinding,
  "core/conversation.background-drawer:web/src/views/chat/BackgroundActivity.tsx": backgroundActivityPlacementBinding,
  "core/conversation.checkpoint-fork:web/src/views/chat/CheckpointForkBar.tsx": checkpointForkPlacementBinding,
  "core/conversation.header:web/src/views/shell/chat/ChatHeaderActions.tsx": conversationHeaderPlacementBinding,
  "core/devices.actions:web/src/views/ConnectionPill.tsx": devicesActionsPlacementBinding,
  "core/devices.actions:web/src/views/Machines.tsx": devicesActionsPlacementBinding,
  "core/devices.actions:web/src/views/machines/AddComputer.tsx": devicesActionsPlacementBinding,
  "core/devices.actions:web/src/views/machines/AddComputerEntry.tsx": devicesActionsPlacementBinding,
  "core/devices.actions:web/src/views/settings/Devices.tsx": devicesActionsPlacementBinding,
  "core/files.browser-toolbar:web/src/views/FileOpenPage.tsx": fileBrowserToolbarPlacementBinding,
  "core/files.browser-toolbar:web/src/views/session/FilesPanel.tsx": fileBrowserToolbarPlacementBinding,
  "core/files.browser-toolbar:web/src/views/session/files/FileOps.tsx": fileBrowserToolbarPlacementBinding,
  "core/files.browser-toolbar:web/src/views/session/files/FileSelection.tsx": fileBrowserToolbarPlacementBinding,
  "core/files.browser-toolbar:web/src/views/session/files/FileView.tsx": fileBrowserToolbarPlacementBinding,
  "core/files.preview-toolbar:web/src/views/session/PreviewPanel.tsx": filePreviewToolbarPlacementBinding,
  "core/files.preview-toolbar:web/src/views/session/files/ArchiveView.tsx": filePreviewToolbarPlacementBinding,
  "core/files.preview-toolbar:web/src/views/session/files/FileView.tsx": filePreviewToolbarPlacementBinding,
  "core/files.workspace-tabs:web/src/views/shell/overlays/SidePanel.tsx": workspaceTabsPlacementBinding,
  "core/files.workspace-tabs:web/src/views/WorktreeActions.tsx": workspaceTabsPlacementBinding,
  "core/files.workspace-tabs:web/src/views/session/ChangesPanel.tsx": workspaceTabsPlacementBinding,
  "core/files.workspace-tabs:web/src/views/session/FilesPanel.tsx": workspaceTabsPlacementBinding,
  "core/files.workspace-tabs:web/src/views/session/GitPanel.tsx": workspaceTabsPlacementBinding,
  "core/files.workspace-tabs:web/src/views/session/ReviewPanel.tsx": workspaceTabsPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/ConnectorThread.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/InboxBar.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/InboxDetail.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/InboxHandOff.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/InboxParts.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.detail-toolbar:web/src/views/inbox/LarkComposer.tsx": inboxDetailToolbarPlacementBinding,
  "core/inbox.list-toolbar:web/src/views/inbox/Inbox.tsx": inboxListToolbarPlacementBinding,
  "core/inbox.list-toolbar:web/src/views/inbox/InboxFolders.tsx": inboxListToolbarPlacementBinding,
  "core/inbox.list-toolbar:web/src/views/inbox/InboxList.tsx": inboxListToolbarPlacementBinding,
  "core/inbox.list-toolbar:web/src/views/inbox/InboxScopes.tsx": inboxListToolbarPlacementBinding,
  "core/message.more:web/src/views/shell/chat/MessageActions.tsx": messageMorePlacementBinding,
  "core/message.footer:web/src/views/shell/chat/MessageActions.tsx": messageFooterPlacementBinding,
  "core/message.footer:web/src/views/shell/chat/ReplyBar.tsx": messageFooterPlacementBinding,
  "core/message.footer:web/src/views/chat/ReplyTranslationButton.tsx": messageFooterPlacementBinding,
  "core/message.selection-toolbar:web/src/views/chat/CommentBar.tsx": selectionToolbarPlacementBinding,
  "core/message.selection-toolbar:web/src/views/chat/PinnedMessagePanel.tsx": selectionToolbarPlacementBinding,
  "core/media.online-meetings:web/src/modules/recording/meetings/MeetingsPage.tsx": onlineMeetingsPlacementBinding,
  "core/media.online-meetings:web/src/modules/recording/meetings/OnlineMeetings.tsx": onlineMeetingsPlacementBinding,
  "core/messages.workspace-toolbar:web/src/views/messages/CollabThread.tsx": messagesWorkspaceToolbarPlacementBinding,
  "core/shell.side-workspace:web/src/views/WorkspaceRow.tsx": workspaceNewTabPlacementBinding,
  "core/media.health-starter:web/src/modules/health/HealthWorkspace.tsx": healthStarterPlacementBinding,
  "core/settings.meeting-auto-join:web/src/views/settings/integrations/FeishuBotSection.tsx": meetingAutoJoinPlacementBinding,
  "core/settings.meeting-auto-join:web/src/views/settings/integrations/MeetingRules.tsx": meetingAutoJoinPlacementBinding,
  "core/messages.workspace-toolbar:web/src/views/messages/Messages.tsx": messagesWorkspaceToolbarPlacementBinding,
  "core/navigation.mobile-tab-bar:web/src/views/shell/navigation/PhoneTabBar.tsx": mobileTabBarPlacementBinding,
  "core/navigation.sidebar-conversation-menu:web/src/views/ConversationMenu.tsx": sidebarConversationMenuPlacementBinding,
  "core/navigation.sidebar-conversation-menu:web/src/views/ConversationMenuItems.tsx": sidebarConversationMenuPlacementBinding,
  "core/navigation.sidebar-conversation-menu:web/src/views/ConversationRowMenu.tsx": sidebarConversationMenuPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/shell/navigation/Sidebar.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/shell/navigation/SidebarDerived.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/SidebarDisplayControls.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/shell/navigation/SidebarRail.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/shell/navigation/SidebarRows.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-conversations:web/src/views/shell/navigation/AllChatsPopover.tsx": sidebarConversationsPlacementBinding,
  "core/navigation.sidebar-header:web/src/views/AssistantSwitcherMenu.tsx": sidebarHeaderPlacementBinding,
  "core/navigation.sidebar-header:web/src/views/shell/navigation/Sidebar.tsx": sidebarHeaderPlacementBinding,
  "core/navigation.sidebar-header:web/src/views/shell/navigation/SidebarDerived.tsx": sidebarHeaderPlacementBinding,
  "core/navigation.sidebar-header:web/src/views/SidebarFullscreenButton.tsx": sidebarHeaderPlacementBinding,
  "core/navigation.sidebar-header:web/src/views/shell/navigation/SidebarRail.tsx": sidebarHeaderPlacementBinding,
  "core/overview.header:web/src/views/Home.tsx": overviewHeaderPlacementBinding,
  "core/overview.header:web/src/views/extensions/OverviewArrange.tsx": overviewHeaderPlacementBinding,
  "core/projects.spaces-actions:web/src/views/SpaceMenu.tsx": projectsSpacesActionsPlacementBinding,
  "core/projects.spaces-actions:web/src/views/SpacePage.tsx": projectsSpacesActionsPlacementBinding,
  "core/projects.spaces-actions:web/src/views/spaces/Space.tsx": projectsSpacesActionsPlacementBinding,
  "core/schedules.attention:web/src/views/assistant/Routines.tsx": routinesAttentionPlacementBinding,
  "core/schedules.attention:web/src/views/assistant/RoutinesAttentionSection.tsx": routinesAttentionPlacementBinding,
  "core/schedules.automation-toolbar:web/src/views/assistant/ExternalWatches.tsx": schedulesAutomationToolbarPlacementBinding,
  "core/schedules.automation-toolbar:web/src/views/assistant/Routines.tsx": schedulesAutomationToolbarPlacementBinding,
  "core/schedules.automation-toolbar:web/src/views/settings-v2/AutomationPage.tsx": schedulesAutomationToolbarPlacementBinding,
  "core/schedules.automation-toolbar:web/src/views/subscriptions/SourcesGraph.tsx": schedulesAutomationToolbarPlacementBinding,
  "core/schedules.automation-toolbar:web/src/views/subscriptions/SubscriptionsPage.tsx": schedulesAutomationToolbarPlacementBinding,
  "core/usage.task-outcomes:web/src/views/assistant/TaskOutcomesSection.tsx": taskOutcomesPlacementBinding,
  "core/tasks.board-toolbar:web/src/core/TasksSlots.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.board-toolbar:web/src/views/assistant/TaskPanel.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.board-toolbar:web/src/views/assistant/TaskWorkspace.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.board-toolbar:web/src/views/assistant/TaskWorkspaceControls.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.board-toolbar:web/src/views/tasks/TasksBasicPage.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.board-toolbar:web/src/views/tasks/TasksViewSwitcher.tsx": tasksBoardToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/core/TasksSlots.tsx": tasksDetailToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/views/assistant/Handoff.tsx": tasksDetailToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/views/assistant/TaskDeliverables.tsx": tasksDetailToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/views/assistant/TaskWatchInfo.tsx": tasksDetailToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/views/tasks/TaskDetailHeaderContext.tsx": tasksDetailToolbarPlacementBinding,
  "core/tasks.detail-toolbar:web/src/views/tasks/TaskDetailView.tsx": tasksDetailToolbarPlacementBinding,
  "core/terminal.history-and-pane-actions:web/src/views/session/TerminalPanel.tsx": terminalActionsPlacementBinding,
  "core/terminal.history-and-pane-actions:web/src/views/session/terminal/PaneActions.tsx": terminalActionsPlacementBinding,
  "core/terminal.history-and-pane-actions:web/src/views/terminal/ShellPage.tsx": terminalActionsPlacementBinding,
  "core/terminal.history-and-pane-actions:web/src/views/terminal/ShellTabs.tsx": terminalActionsPlacementBinding,
  "core/terminal.history-and-pane-actions:web/src/views/terminal/TerminalPage.tsx": terminalActionsPlacementBinding,
  "core/web-and-document-preview.toolbar:web/src/views/link/LinkPanel.tsx": webPreviewToolbarPlacementBinding,
};

describe("Web placement composition root", () => {
  it("issues unique region and entry IDs in the wire namespaces", () => {
    const ids = new Set<string>();
    const verify = (id: string, pattern: RegExp) => {
      expect(id).toMatch(pattern);
      expect(id).toMatch(/^(core\/[^/]+|module\/[^/]+\/[^/]+)$/);
      expect(ids.has(id), `Duplicate placement ID ${id}`).toBe(false);
      ids.add(id);
    };
    for (const region of regions) {
      verify(region.id, regionIDPattern);
      if ("entries" in region) region.entries.forEach((entry) => verify(entryID(entry), entryIDPattern));
      if ("pendingEntries" in region) region.pendingEntries.forEach((entry) => verify(entryID(entry), entryIDPattern));
    }
  });

  it("matches each declared host and its entries to the live bindings in both directions", () => {
    const hosts: string[] = [];
    for (const region of regions) {
      if (!("migratedHosts" in region)) continue;
      for (const path of region.migratedHosts) {
        const key = `${region.id}:${path}`;
        hosts.push(key);
        expect(existsSync(new URL(path, repoRoot)), path).toBe(true);
        const binding = boundHosts[key];
        expect(binding?.region, key).toBe(region.id);
        expect(Object.keys(binding.entries).sort(), key).toEqual(region.entries.map(entryID).sort());
      }
    }
    expect(hosts.sort()).toEqual(Object.keys(boundHosts).sort());
    expect(sidebarConversationsPlacementBinding.entries["core/navigation.conversation-row-direction-badge"].defaultVisibility).toBe("hidden");
  });

  it("keeps existing navigation attributes under the navigation owner", () => {
    const legacy = regions.flatMap((region) => "owner" in region && region.owner === "navigation"
      ? [[region.kind, region.field]]
      : []);
    expect(legacy.sort()).toEqual([
      ["grouped_nav", "pages"], ["ordered_items", "overview"],
    ]);
  });

  it("reconciles Phase 7-0, Phase 8-1, and Phase 8-2 bindings against WEB_UI_PLACEMENT_REGISTRY", () => {
    for (const binding of [
      sidebarAgentsPlacementBinding,
      sidebarFooterPlacementBinding,
      sidebarHoverCardPlacementBinding,
      usagePopoverPlacementBinding,
      conversationChromePlacementBinding,
      conversationTaskTrayPlacementBinding,
      composerStatusBarPlacementBinding,
      headerActionsPlacementBinding,
      headerOverflowPlacementBinding,
      attachmentsMenuPlacementBinding,
      composerTrailingPlacementBinding,
      messageProcessBlocksPlacementBinding,
    ]) {
      const region = regions.find((r) => r.id === binding.region);
      expect(region, binding.region).toBeDefined();
      expect("entries" in region! && region.entries.map(entryID).sort()).toEqual(
        Object.keys(binding.entries).sort(),
      );
    }
  });
});
