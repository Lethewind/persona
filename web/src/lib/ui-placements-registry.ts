import type { SettingsV2Route } from "./settings/compat-routes";

type StableID = `core/${string}` | `module/${string}/${string}`;

type ManagedEntry = {
  id: StableID;
  management: {
    labelKey: string;
    route: SettingsV2Route;
    owner?: "source_manager";
  };
};

type Entry = StableID | ManagedEntry;
type Region = { id: StableID } & (
  | { kind: "grouped_nav"; access: "editable"; owner: "navigation"; field: "pages"; entries: readonly Entry[] }
  | {
    kind: "ordered_items"; access: "editable"; owner: "ui_placements"; entries: readonly Entry[];
    migratedHosts?: readonly string[];
    pendingEntries?: readonly Entry[];
  }
  | { kind: "ordered_items"; access: "editable"; owner: "navigation"; field: "overview"; entries: readonly Entry[] }
  | { kind: "content_surface"; access: "editable"; views: "authorized"; entries?: readonly Entry[]; migratedHosts?: readonly string[] }
  | { kind: "content_surface"; access: "host_protected"; entries?: readonly Entry[] }
);

function items<const ID extends StableID, const Entries extends readonly Entry[]>(id: ID, ...entries: Entries) {
  return { id, kind: "ordered_items", access: "editable", owner: "ui_placements", entries } as const;
}

function surface<const ID extends StableID>(id: ID) {
  return { id, kind: "content_surface", access: "editable", views: "authorized" } as const;
}

function protectedSurface<const ID extends StableID>(id: ID) {
  return { id, kind: "content_surface", access: "host_protected" } as const;
}

function managed<const ID extends StableID>(
  id: ID, labelKey: string, route: SettingsV2Route, owner?: "source_manager",
) {
  return { id, management: { labelKey, route, owner } } as const;
}

/**
 * Web regions grouped by area. Each migratedHosts path identifies a consumer of that region's binding.
 * Keep entries awaiting a Web binding in pendingEntries.
 * Named entries represent controls or source families, such as conversation references. The host supplies the actual
 * resources, extension contributions and authorized views. Host-protected paths share one policy and stay reachable
 * through the host in both editable chrome and protected surfaces.
 */
export const WEB_UI_PLACEMENT_REGISTRY = {
  "agents.directory-actions": [
    {
      ...items("core/agents.directory-actions", "core/agents.directory-search", "core/agents.directory-filters",
        "core/agents.directory-grouping", "core/agents.directory-sort", "core/agents.directory-style",
        "core/agents.directory-new-agent", "core/agents.directory-new-terminal", "core/agents.directory-shell",
        "core/agents.directory-terminal-history", "core/agents.directory-new-in-group", "core/agents.directory-group-actions"),
      migratedHosts: [
        "web/src/views/AgentsPage.tsx",
        "web/src/views/agents/AgentChatListControls.tsx",
        "web/src/views/agents/AgentFilterMenu.tsx",
        "web/src/views/agents/AgentsAdd.tsx",
        "web/src/views/agents/AgentsDirectory.tsx",
        "web/src/views/agents/AgentsView.tsx",
        "web/src/views/agents/GroupedSessions.tsx",
        "web/src/views/agents/LocalAgentsTab.tsx",
      ],
    },
  ],
  "agents.history-archived-and-comparison": [
    {
      ...items("core/agents.history-actions", "core/agents.history-filter", "core/agents.history-resume", "core/agents.history-refresh",
        "core/agents.history-restore", "core/agents.history-compare-runs"),
      migratedHosts: [
        "web/src/views/CompareRuns.tsx",
        "web/src/views/agents/AgentArchives.tsx",
        "web/src/views/agents/HistoryBrowser.tsx",
      ],
    },
    surface("core/agents.history-content"),
  ],
  "agents.launch-and-worktree-actions": [
    { ...surface("core/agents.launch-surface"), entries: ["module/execution-pools/advanced.options"] },
    {
      ...items(
        "core/agents.launch-bar",
        "core/agents.launch-machine",
        "core/agents.launch-workspace",
        "core/agents.launch-empty-start",
        "core/agents.launch-recent-setups",
        "core/agents.launch-worktree",
        "core/agents.launch-compare-runs",
        "core/agents.launch-engine-host",
      ),
      migratedHosts: ["web/src/pages/staged-new-agent/StagedNewAgentPage.tsx"],
    },
    {
      ...items("core/agents.worktree-actions", "core/agents.worktree-open", "core/agents.worktree-new-agent",
        "core/agents.worktree-new-child", "core/agents.worktree-project-groups", "core/agents.worktree-rename", "core/agents.worktree-copy-name",
        "core/agents.worktree-copy-path", "core/agents.worktree-parent", "core/agents.worktree-close",
        "core/agents.worktree-delete", "core/agents.worktree-close-space"),
      migratedHosts: [
        "web/src/views/WorktreeActions.tsx",
        "web/src/views/WorktreeActionsMenu.tsx",
      ],
    },
  ],
  "agents.row-menu": [
    {
      ...items("core/agents.row-menu", "core/agents.row-seen", "core/agents.row-promote-unread", "core/agents.row-attach", "core/agents.row-open-spatial",
        "core/agents.row-open-split", "core/agents.row-pin", "core/agents.row-select", "core/agents.row-rename", "core/agents.row-mute",
        "core/agents.row-snooze",
        "core/agents.row-hand-off", "core/agents.row-link-todo", "core/agents.row-unlink-todo", "core/agents.row-move-direction",
        "core/agents.row-copy-folder", "core/agents.row-copy-resume", "core/agents.row-archive", "core/agents.row-close", "core/agents.row-delete"),
      migratedHosts: [
        "web/src/views/AgentMenus.tsx",
        "web/src/views/AgentRowMenu.tsx",
        "web/src/views/agents/AgentSelectionBar.tsx",
        "web/src/views/agents/LocalAgentsTab.tsx",
        "web/src/views/chat/SessionMenuDialogs.tsx",
      ],
    },
  ],
  "agents.workspace-board": [
    {
      ...items("core/agents.workspace-board-toolbar", "core/agents.board-select", "core/agents.board-move", "core/agents.board-pin",
        "core/agents.board-rename", "core/agents.board-reorder"),
      migratedHosts: [
        "web/src/views/WorkspaceBoard.tsx",
        "web/src/views/workspace-board/BulkControls.tsx",
      ],
    },
    surface("core/agents.workspace-board-content"),
  ],
  "conversation.activity-and-accessories": [
    protectedSurface("core/conversation.activity-status"),
    {
      ...items(
        "core/conversation.chrome",
        "core/conversation.nav-rail",
        "core/conversation.relation-bar",
        "core/conversation.topics-bar",
        "core/conversation.pinned-anchor-bar",
        "core/conversation.goal-bar",
        "core/conversation.running-status-bar",
        "core/conversation.queue-strip",
        "core/conversation.question-outline",
      ),
      // ChatView reads projectConversationChrome and draws the hidden-by-default question outline from it.
      migratedHosts: ["web/src/views/shell/chat/ChatView.tsx"],
    },
    {
      ...items(
        "core/conversation.nav-rail-bucket",
        "core/conversation.nav-rail-bucket-jump",
        "core/conversation.nav-rail-bucket-retry",
      ),
      migratedHosts: ["web/src/views/chat/NavRail.tsx"],
    },
    {
      ...items(
        "core/conversation.checkpoint-fork",
        "core/conversation.checkpoint-fork-adopt",
        "core/conversation.checkpoint-fork-discard",
      ),
      migratedHosts: ["web/src/views/chat/CheckpointForkBar.tsx"],
    },
    {
      ...items("core/conversation.rewind", "core/conversation.rewind-turn"),
      migratedHosts: ["web/src/views/chat/RewindHere.tsx"],
    },
    {
      ...items(
        "core/conversation.compact-window",
        "core/conversation.compact-window-override",
        "core/conversation.compact-window-apply-global",
      ),
      migratedHosts: ["web/src/views/chat/SessionInsightsPopover.tsx"],
    },
    {
      ...items(
        "core/conversation.background-drawer",
        "core/conversation.background-mark-seen",
        "core/conversation.background-open-routines",
      ),
      migratedHosts: ["web/src/views/chat/BackgroundActivity.tsx"],
    },
    {
      ...items(
        "core/conversation.queue-wait",
        "core/conversation.queue-view-output",
      ),
      // The button is authored in the lazy QueueBackgroundWait child rendered by the registered QueuePanel host.
      migratedHosts: ["web/src/views/chat/QueueBackgroundWait.tsx"],
    },
    {
      ...items(
        "core/conversation.task-tray",
        "core/conversation.task-tray-bar",
        "core/conversation.task-tray-needs",
        "core/conversation.task-tray-running",
        "core/conversation.task-tray-verify",
        "core/conversation.task-tray-parked",
        "core/conversation.task-tray-review",
        "core/conversation.task-tray-finished",
        "core/conversation.task-tray-wrapup",
        "core/conversation.task-tray-summary",
        "core/conversation.decision-reply-images",
      ),
      migratedHosts: ["web/src/views/assistant/DecisionReply.tsx"],
    },
    items(
      "core/composer.status-bar",
      "core/composer.status-source",
      "core/composer.status-workspace",
      "core/composer.status-quota",
    ),
    items("core/conversation.accessory-actions", "core/conversation.activity-session-info",
      "core/conversation.activity-copy-command", "core/conversation.activity-filter-highlights"),
    surface("core/conversation.accessory-content"),
  ],
  "conversation.attachments-menu": [
    items("core/composer.attachments-menu", "core/composer.reference-workspace",
      "core/composer.reference-repository", "core/composer.reference-role",
      "core/composer.reference-direction"),
    surface("core/composer.attachment-tray"),
    {
      ...items("core/composer.attachment-preview-tools", "core/composer.attachment-annotate-box",
        "core/composer.attachment-annotate-pen", "core/composer.attachment-crop"),
      migratedHosts: ["web/src/views/chat/ImageEditor.tsx"],
      pendingEntries: [
        "core/composer.attachment-undo", "core/composer.attachment-redo", "core/composer.attachment-remove-pasted-text",
      ],
    },
  ],
  "conversation.composer-actions": [
    {
      ...items("core/composer.actions", "core/composer.open-attachments",
        managed("core/composer.model", "settings-v2.cat_models", { category: "models" }, "source_manager"),
        managed("module/voice/dictation", "settings-assistantsettings.dictation_engine",
          { category: "integrations", integrationSub: "builtin_module:voice", anchor: "voice-dictation" }, "source_manager"),
        "core/composer.context-meter", "core/composer.attach-local", "core/composer.attach-plan",
        "core/composer.reference-file", "core/composer.reference-session", "core/composer.reference-skill",
        "core/composer.permission-mode", "core/composer.follow-up-mode"),
      migratedHosts: [
        "web/src/views/shell/chat/Composer.tsx",
        "web/src/views/shell/chat/ComposerPanel.tsx",
        "web/src/views/shell/chat/ComposerPinnedTool.tsx",
        "web/src/views/chat/ContextMeter.tsx",
      ],
    },
    {
      ...items("core/composer.draft-tools", "core/composer.draft-preview"),
      migratedHosts: ["web/src/views/shell/chat/Composer.tsx", "web/src/views/chat/ComposerOverlays.tsx"],
    },
    {
      ...items("core/composer.trailing-actions", "module/voice/call", "core/composer.quota-ring"),
      migratedHosts: ["web/src/views/chat/ComposerQuotaRing.tsx"],
    },
    {
      ...items("core/model.agy-accounts", "core/model.agy-manage-accounts"),
      migratedHosts: ["web/src/ui/model-panel/AgyAccountStrip.tsx"],
    },
    protectedSurface("core/composer.input-and-delivery"),
  ],
  "conversation.header-actions": [
    // Fixed header controls are separate from the movable toolbar.
    items("core/conversation.header-actions", "core/conversation.team", "core/conversation.screen", "core/conversation.open-spatial",
      "core/conversation.terminal-switch", "core/conversation.takeover-button", "core/conversation.space-actions",
      "core/conversation.module-actions", "core/conversation.panel-open-page", "core/conversation.panel-beside",
      "core/conversation.panel-lead"),
    surface("core/conversation.header-title"),
  ],
  "conversation.header-overflow": [
    items("core/conversation.header-overflow", "core/conversation.panel-open-window", "core/conversation.panel-remove-task",
      "core/conversation.mark-read", "core/conversation.space-agents",
      "core/conversation.assistant-profile",
      "core/conversation.assistant-info-copy", "core/conversation.manage-reviews",
      "core/conversation.todo-detail", "core/conversation.link-todo", "core/conversation.relink-todo",
      "core/conversation.unlink-todo", "core/conversation.attach-live",
      "core/conversation.side-sessions",
      "core/conversation.resume-terminal", "core/conversation.take-over", "core/conversation.continue-takeover",
      "core/conversation.review-session",
      "core/conversation.review-session-with", "core/conversation.compare-runs", "core/conversation.preview",
      "core/conversation.open-in-lark",
      "core/conversation.important-turns", "core/conversation.session-info",
      "core/conversation.rename-space",
      "core/conversation.copy-folder", "core/conversation.copy-resume-command",
      "core/conversation.restore", "core/conversation.close",
      "core/conversation.project", "core/conversation.back-to-main", "core/conversation.mark-seen"),
  ],
  "conversation.header-tasks-placement": [
    {
      ...items(
        "core/conversation.header",
        "core/conversation.tasks",
        "core/conversation.locate-in-sidebar",
        "core/conversation.session-overview",
        "core/conversation.files",
        "core/conversation.new-chat",
        "core/conversation.share",
        "core/conversation.find",
        managed("core/conversation.knowledge", "settings-v2.cat_knowledge", { category: "knowledge" }, "source_manager"),
        "core/conversation.ask-on-side",
        "core/conversation.rename",
        "core/conversation.auto-rename",
        "core/conversation.export",
        "core/conversation.archive",
        "core/conversation.terminal",
        "core/conversation.compact",
        "core/conversation.new-segment",
        "core/conversation.clear",
        "core/conversation.new-main",
        "core/conversation.pin",
        "core/conversation.group",
        "core/conversation.mute",
        "core/conversation.git",
        "core/conversation.review-changes",
        "core/conversation.copy-session-id",
        "core/conversation.delete",
        "core/conversation.move-direction",
        "core/conversation.background-activity",
        "core/conversation.direction-handoff",
        "core/conversation.rewind-list",
        "core/conversation.extension-panels",
        "core/conversation.chat-width",
        "core/conversation.bot-chats",
      ),
      migratedHosts: ["web/src/views/shell/chat/ChatHeaderActions.tsx"],
    },
  ],
  "conversation.interactive-cards": [
    protectedSurface("core/conversation.interactive-cards"),
  ],
  "conversation.message-footer": [
    {
      ...items("core/message.footer", "core/message.copy", "core/message.fork", "core/message.quote",
        "core/message.translate", "core/message.turn-usage", "core/message.pin", "core/message.forward",
        "core/message.share-image", "core/message.star", "core/message.save-as-prompt",
        "core/message.edit", "core/message.select-text", "core/message.scroll-to-top",
        "core/message.use-as-context", "core/message.rewind-conversation", "core/message.rewind-code",
        "core/message.rewind-fork", "core/message.add-to-outline", "core/message.react", "core/message.delete"),
      migratedHosts: [
        "web/src/views/shell/chat/MessageActions.tsx",
        "web/src/views/shell/chat/ReplyBar.tsx",
        "web/src/views/chat/ReplyTranslationButton.tsx",
        "web/src/views/chat/MessageOutlineSlot.tsx",
        "web/src/views/chat/MessageReactions.tsx",
      ],
    },
  ],
  "conversation.message-overflow": [
    items(
      "core/message.process-blocks",
      "core/message.background-activity",
      "core/message.turn-memory",
      "core/message.thinking-block",
      "core/message.work-steps",
      "core/message.answer-body",
      "core/message.turn-sources",
      "core/message.turn-changes",
    ),
    {
      ...items("core/message.more",
        "core/message.read-side-threads", "core/message.send-to-parent", "core/message.promote-side-question",
        "core/message.publish-review", "core/message.pick-for-forward"),
      migratedHosts: ["web/src/views/shell/chat/MessageActions.tsx"],
      pendingEntries: ["core/message.edit-comment", "core/message.remove-comment", "core/message.jump-to-comment"],
    },
  ],
  "conversation.message-selection": [
    {
      ...items("core/message.selection-toolbar", "core/message.selection-copy", "core/message.selection-share",
        "core/message.selection-translate", "core/message.selection-ask-on-side", "core/message.selection-add-image"),
      migratedHosts: [
        "web/src/views/chat/CommentBar.tsx",
        "web/src/views/chat/PinnedMessagePanel.tsx",
      ],
    },
  ],
  "conversation.link-routing": [
    {
      ...items("core/link-routing", "core/link-routing.choose-machine", "core/link-routing.remember-rule"),
      migratedHosts: [
        "web/src/views/shell/chat/ChatView.tsx",
        "web/src/views/session/TerminalPanel.tsx",
        "web/src/views/link/LinkRoutingPickerOverlay.tsx",
      ],
    },
  ],
  "conversation.overlay-and-side-chat": [
    surface("core/conversation.overlay"),
    surface("core/conversation.side-chat"),
    {
      ...items("core/conversation.side-chat-actions", "core/conversation.side-chat-new", "core/conversation.side-chat-history",
        "core/conversation.derived-chat-search", "core/conversation.derived-chat-filter"),
      migratedHosts: [
        "web/src/views/chat/SideQuestionPanel.tsx",
        "web/src/views/assistant/DerivedChatsPopover.tsx",
      ],
    },
  ],
  "conversation.reply-attachments": [
    surface("core/message.attachment-preview"),
    {
      ...items("core/message.attachment-actions", "core/message.attachment-edit",
        "core/message.attachment-download", "core/message.attachment-comment", "core/message.attachment-open-in-files"),
      migratedHosts: ["web/src/views/chat/ImageViewer.tsx"],
      pendingEntries: [
        "core/message.attachment-copy",
      ],
    },
  ],
  "conversation.search-topics-and-pins": [
    surface("core/conversation.search-results"),
    {
      ...items("core/conversation.search-topics-and-pins", "core/conversation.pins-share"),
      migratedHosts: ["web/src/views/chat/PinnedMessagePanel.tsx"],
      pendingEntries: [
        "core/conversation.search-history", "core/conversation.topics-toggle", "core/conversation.topics-mainline",
        "core/conversation.topics-summary", "core/conversation.pins-jump", "core/conversation.pins-switch",
        "core/conversation.pins-copy",
      ],
    },
  ],
  "conversation.session-tabs": [
    items("core/conversation.session-tabs", "core/conversation.all-chats",
      "core/conversation.list-derived-chats", "core/conversation.rail-previous-important",
      "core/conversation.rail-next-important", "core/conversation.rail-filter"),
  ],
  "conversation.sharing-and-review": [
    surface("core/conversation.sharing-and-review"),
  ],
  "devices.actions-and-status": [
    {
      ...items("core/devices.actions", "core/devices.view-mode", "core/devices.load-definition", "core/devices.add-computer",
        "core/devices.copy-setup", "core/devices.share-setup", "core/devices.connection-details",
        managed("core/devices.paired-devices", "settings-v2.cat_devices", { category: "devices" }),
        "core/devices.work-dir"),
      migratedHosts: [
        "web/src/views/Machines.tsx",
        "web/src/views/machines/AddComputer.tsx",
        "web/src/views/machines/AddComputerEntry.tsx",
        "web/src/views/machines/MachineDetail.tsx",
        "web/src/views/settings/Devices.tsx",
        "web/src/views/ConnectionPill.tsx",
      ],
    },
    protectedSurface("core/devices.status"),
  ],
  "devices.screen-sharing-toolbar": [
    {
      ...items("core/devices.screen-sharing-toolbar", "core/devices.screen-share-mode"),
      migratedHosts: ["web/src/modules/screen-share/ScreenView.tsx"],
    },
    protectedSurface("core/devices.screen-sharing-session"),
  ],
  "execution.pool-studio-actions": [
    {
      ...items("core/execution.pool-studio-actions", "core/execution.pool-usage", "core/execution.pool-definitions",
        "core/execution.topology-zones"),
      migratedHosts: [
        "web/src/modules/execution-pools/PoolsStudioView.tsx",
        "web/src/modules/execution-pools/TopologyZonesCard.tsx",
      ],
      pendingEntries: [
        "core/execution.route-check",
      ],
    },
  ],
  "extensions.content-surfaces": [
    { ...surface("core/extensions.native-content"), entries: ["core/navigation.extension-conversation"] },
    surface("core/extensions.readable-web-surfaces"),
  ],
  "extensions.dashboards-and-published-pages": [
    surface("core/extensions.dashboards"),
    surface("core/extensions.published-page"),
    {
      ...items("core/extensions.published-pages-toolbar", "core/extensions.published-refresh", "core/extensions.published-filter",
        "core/extensions.published-sign-out", "core/extensions.published-delete"),
      migratedHosts: ["web/src/views/artifacts/PublishedPages.tsx"],
    },
  ],
  "files.browser-toolbar-and-menu": [
    {
      ...items("core/files.browser-toolbar", "core/files.tree", "core/files.hidden-files", "core/files.touched-only",
        "core/files.new-folder",
        "core/files.new-text", "core/files.upload", "core/files.open", "core/files.download", "core/files.rename",
        "core/files.move", "core/files.copy-to", "core/files.copy-path", "core/files.delete"),
      migratedHosts: [
        "web/src/views/session/FilesPanel.tsx",
        "web/src/views/session/files/FileView.tsx",
        "web/src/views/session/files/FileOps.tsx",
        "web/src/views/session/files/FileSelection.tsx",
        "web/src/views/FileOpenPage.tsx",
      ],
    },
  ],
  "files.preview-surface": [
    surface("core/files.preview"),
    {
      ...items("core/files.preview-toolbar", "core/files.view-mode", "core/files.edit", "core/files.review-comments",
        "core/files.publish-review", "core/files.preview-reload", "core/files.preview-history",
        "core/files.preview-port", "core/files.archive-entry-download", "core/files.archive-filter"),
      migratedHosts: [
        "web/src/views/session/files/FileView.tsx",
        "web/src/views/session/PreviewPanel.tsx",
        "web/src/views/session/files/ArchiveView.tsx",
      ],
    },
  ],
  "files.workspace-tabs-and-git": [
    {
      ...items("core/files.workspace-tabs", "core/files.workspace-browser", "core/files.workspace-git", "core/files.workspace-changes",
        "core/files.workspace-review", "core/files.git-refresh", "core/files.git-history", "core/files.diff-scope",
        "core/files.diff-view", "core/files.review-commit", "core/files.worktree-menu"),
      migratedHosts: [
        "web/src/views/session/GitPanel.tsx",
        "web/src/views/session/ChangesPanel.tsx",
        "web/src/views/session/ReviewPanel.tsx",
        "web/src/views/session/FilesPanel.tsx",
        "web/src/views/shell/overlays/SidePanel.tsx",
        "web/src/views/WorktreeActions.tsx",
      ],
    },
  ],
  "inbox.detail-toolbar-and-reply": [
    {
      ...items("core/inbox.detail-toolbar", "core/inbox.link-task", "core/inbox.create-todo", "core/inbox.open-source",
        "core/inbox.hand-off", "core/inbox.detail-status", "core/inbox.reply-quote", "core/inbox.handoff-images"),
      pendingEntries: ["core/inbox.knowledge", "core/inbox.reply-attachment", "core/inbox.reply-mention"],
      migratedHosts: [
        "web/src/views/inbox/InboxBar.tsx",
        "web/src/views/inbox/InboxDetail.tsx",
        "web/src/views/inbox/InboxParts.tsx",
        "web/src/views/inbox/ConnectorThread.tsx",
        "web/src/views/inbox/LarkComposer.tsx",
        "web/src/views/inbox/InboxHandOff.tsx",
      ],
    },
    protectedSurface("core/inbox.reply-delivery"),
  ],
  "inbox.list-toolbar-and-selection": [
    {
      ...items("core/inbox.list-toolbar", "core/inbox.search", "core/inbox.filters", "core/inbox.folders",
        "core/inbox.source-scopes", "core/inbox.history", "core/inbox.history-refresh", "core/inbox.selection-actions"),
      migratedHosts: [
        "web/src/views/inbox/Inbox.tsx",
        "web/src/views/inbox/InboxFolders.tsx",
        "web/src/views/inbox/InboxList.tsx",
        "web/src/views/inbox/InboxScopes.tsx",
      ],
    },
  ],
  "knowledge.browser-toolbar-and-content": [
    {
      ...items("core/knowledge.toolbar", "core/knowledge.search", "core/knowledge.filter-kind"),
      migratedHosts: ["web/src/views/knowledge/KBList.tsx"],
      pendingEntries: [
        "core/knowledge.map", "core/knowledge.map-view", "core/knowledge.map-zoom",
        "core/knowledge.ask", "core/knowledge.open-agent", "core/knowledge.move-project",
        "core/knowledge.rename-project", "core/knowledge.add-milestone", "core/knowledge.show-lessons",
      ],
    },
    surface("core/knowledge.document"),
  ],
  "media.health-and-intake": [
    items("core/media.health-intake-toolbar"),
    surface("core/media.health-intake-surface"),
    items("core/media.health-starter", "module/health/starter-prompts", "module/health/starter-retry"),
  ],
  "media.recording-and-voice": [
    items("core/media.voice-and-recording-toolbar",
      managed("module/voice/voice-menu", "settings-assistantsettings.dictation_service",
        { category: "integrations", integrationSub: "builtin_module:voice" }, "source_manager"),
      "module/voice/type-line", "module/voice/captions", "module/voice/picture-in-picture",
      managed("module/recording/meeting-quick-start", "settings-assistantsettings.meetings_title",
        { category: "integrations", integrationSub: "builtin_module:recording", anchor: "meetings" }, "source_manager")),
    {
      ...items("core/media.online-meetings", "module/recording/online-meetings"),
      migratedHosts: [
        "web/src/modules/recording/meetings/MeetingsPage.tsx",
        "web/src/modules/recording/meetings/OnlineMeetings.tsx",
      ],
    },
    protectedSurface("core/media.live-call-and-recording"),
  ],
  "messages.workspace-toolbar": [
    {
      ...items("core/messages.workspace-toolbar", "core/messages.pin", "core/messages.refresh", "core/messages.new-collaboration",
        managed("core/messages.settings", "messages.messages_settings", { category: "notifications" }),
        "core/messages.collaboration-mentions", "core/messages.collaboration-quarantine",
        "core/messages.collaboration-next-round", "core/messages.collaboration-chair-advice",
        "core/messages.collaboration-result-links"),
      migratedHosts: [
        "web/src/views/messages/Messages.tsx",
        "web/src/views/messages/CollabThread.tsx",
      ],
    },
    surface("core/messages.thread"),
  ],
  "navigation.mobile-tab-bar": [
    {
      ...items("core/navigation.mobile-tab-bar", "core/navigation.phone-messages", "core/navigation.phone-external-chats"),
      migratedHosts: ["web/src/views/shell/navigation/PhoneTabBar.tsx"],
    },
  ],
  "navigation.sidebar-conversation-content": [
    {
      ...surface("core/navigation.sidebar-conversations"),
      entries: [
        "core/navigation.conversation-display",
        "core/navigation.conversation-create",
        "core/navigation.conversation-status-counts",
        "core/navigation.conversation-hover-card",
        "core/navigation.conversation-view-all",
        "core/navigation.conversation-pinned-section",
        "core/navigation.conversation-tag-groups",
        "core/navigation.conversation-waiting-section",
        "core/navigation.conversation-recent-section",
        "core/navigation.conversation-direction-todos",
        "core/navigation.conversation-direction-details",
        "core/navigation.conversation-row-todo-tag",
        "core/navigation.conversation-row-machine",
        "core/navigation.conversation-row-origin",
        "core/navigation.conversation-row-timestamp",
        "core/navigation.conversation-row-secondary-hints",
        "core/navigation.conversation-row-direction-badge",
        "core/navigation.conversation-create-direction",
        "core/navigation.conversation-direction-todo-tree",
      ],
      migratedHosts: [
        "web/src/views/shell/navigation/Sidebar.tsx",
        "web/src/views/shell/navigation/SidebarDerived.tsx",
        "web/src/views/SidebarDirections.tsx",
        "web/src/views/SidebarDirectionContents.tsx",
        "web/src/views/SidebarDirectionTodoTree.tsx",
        "web/src/views/SidebarDisplayControls.tsx",
        "web/src/views/shell/navigation/SidebarRail.tsx",
        "web/src/views/shell/navigation/SidebarRows.tsx",
        "web/src/views/shell/navigation/AllChatsPopover.tsx",
      ],
    },
    items(
      "core/navigation.sidebar-hover-card",
      "core/navigation.hover-preview",
      "core/navigation.hover-chips",
      "core/navigation.hover-activity",
      "core/navigation.hover-machine",
      "core/navigation.hover-workspace",
      "core/navigation.hover-branch",
      "core/navigation.hover-source",
      "core/navigation.hover-todo",
    ),
    {
      ...items(
        "core/navigation.sidebar-agents",
        "core/navigation.sidebar-agents-section",
        "core/navigation.sidebar-agents-counts",
        "core/navigation.sidebar-agents-pinned-chip",
        "core/navigation.sidebar-agents-display",
        "core/navigation.sidebar-agents-add",
        "core/navigation.sidebar-history",
        "core/navigation.sidebar-terminal",
        "core/navigation.sidebar-agents-archives",
        "core/navigation.sidebar-agents-mark-all-seen",
        "core/navigation.sidebar-agents-snoozed",
        "core/navigation.sidebar-agents-hidden",
      ),
      migratedHosts: [
        "web/src/views/shell/navigation/Sidebar.tsx",
        "web/src/views/agents/LocalAgentsTab.tsx",
        "web/src/views/agents/SnoozedAgentsSection.tsx",
        "web/src/views/agents/ShowHiddenSessionsNotice.tsx",
      ],
    },
    items(
      "core/navigation.sidebar-footer",
      "core/navigation.sidebar-spaces",
      "core/navigation.sidebar-usage",
    ),
  ],
  "navigation.sidebar-conversation-menu": [
    {
      ...items(
        "core/navigation.sidebar-conversation-menu",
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
      ),
      migratedHosts: [
        "web/src/views/ConversationMenu.tsx",
        "web/src/views/ConversationMenuItems.tsx",
        "web/src/views/ConversationRowMenu.tsx",
      ],
    },
  ],
  "navigation.sidebar-header": [
    {
      ...items("core/navigation.sidebar-header", "core/navigation.search-chats", "core/navigation.open-split",
        "core/navigation.theme", "core/navigation.fullscreen"),
      migratedHosts: [
        "web/src/views/AssistantSwitcherMenu.tsx",
        "web/src/views/shell/navigation/Sidebar.tsx",
        "web/src/views/shell/navigation/SidebarDerived.tsx",
        "web/src/views/SidebarFullscreenButton.tsx",
        "web/src/views/shell/navigation/SidebarRail.tsx",
      ],
    },
    {
      ...protectedSurface("core/navigation.assistant-switcher"),
      entries: [
        "core/navigation.switch-assistant", "core/navigation.new-assistant",
        managed("core/navigation.manage-assistants", "sidebar.manage_assistants", { category: "assistant", anchor: "managers" }),
      ],
    },
  ],
  "navigation.sidebar-pages": [
    { id: "core/navigation.sidebar-pages", kind: "grouped_nav", access: "editable", owner: "navigation", field: "pages", entries: [
      "core/navigation.overview", "core/navigation.inbox", "core/navigation.messages", "core/navigation.starred",
      "core/navigation.workspace-board", "core/navigation.todos", "core/navigation.tasks", "core/navigation.routines",
      managed("core/navigation.knowledge", "settings-v2.cat_knowledge", { category: "knowledge" }, "source_manager"),
      "core/navigation.computers", "core/navigation.reviews", "core/navigation.published-pages",
      managed("module/personal-todos/page", "settings-labs.personal_todos_module_title",
        { category: "integrations", integrationSub: "builtin_module:personal-todos" }, "source_manager"),
    ] },
    {
      ...items("core/navigation.page-pin", "core/navigation.pin-to-sidebar"),
      migratedHosts: [
        "web/src/views/PinPageButton.tsx",
        "web/src/views/assistant/Routines.tsx",
        "web/src/views/knowledge/KBList.tsx",
        "web/src/views/inbox/Inbox.tsx",
        "web/src/views/tasks/TasksBasicPage.tsx",
        "web/src/views/Machines.tsx",
      ],
    },
  ],
  "overview.cards-and-sections": [
    { id: "core/overview.cards-and-sections", kind: "ordered_items", access: "editable", owner: "navigation", field: "overview", entries: [
      "core/overview.computers", "core/overview.tokens", "core/overview.knowledge", "core/overview.persona",
    ] },
    surface("core/overview.card-content"),
  ],
  "overview.header-and-arrangement": [
    {
      ...items("core/overview.header", "core/overview.follow-all"),
      migratedHosts: [
        "web/src/views/Home.tsx",
        "web/src/views/extensions/OverviewArrange.tsx",
      ],
    },
    protectedSurface("core/overview.arrangement-editor"),
  ],
  "projects-and-spaces.actions": [
    {
      ...items("core/projects.spaces-actions", "core/projects.space-history", "core/projects.space-new-chat",
        "core/projects.space-refresh", "core/projects.space-pin", "core/projects.space-mute", "core/projects.space-edit-readme",
        "core/projects.space-archive", "core/projects.space-link-todo", "core/projects.space-unlink-todo"),
      migratedHosts: [
        "web/src/views/SpacePage.tsx",
        "web/src/views/spaces/Space.tsx",
        "web/src/views/SpaceMenu.tsx",
      ],
    },
    surface("core/projects.space-entries"),
  ],
  "reviews.center-and-weekly-review": [
    surface("core/reviews.center"),
    surface("core/reviews.weekly-review"),
    protectedSurface("core/reviews.live-call"),
  ],
  "schedules.automation-toolbar": [
    {
      ...items("core/schedules.automation-toolbar", "core/schedules.new-routine", "core/schedules.run-routine",
        "core/schedules.skip-next", "core/schedules.edit-routine", "core/schedules.delete-routine",
        "core/schedules.remove-watch", "core/schedules.refresh-subscriptions", "core/schedules.filter-sources",
        "core/schedules.usage-task-outcomes"),
      migratedHosts: [
        "web/src/views/assistant/Routines.tsx",
        "web/src/views/assistant/ExternalWatches.tsx",
        "web/src/views/subscriptions/SubscriptionsPage.tsx",
        "web/src/views/subscriptions/SourcesGraph.tsx",
        "web/src/views/settings-v2/AutomationPage.tsx",
      ],
    },
    {
      ...items(
        "core/schedules.attention",
        "core/schedules.attention-open-chat",
        "core/schedules.attention-discuss-main",
        "core/schedules.attention-mark-handled",
        "core/schedules.attention-mark-seen",
        "core/schedules.attention-toggle-quiet",
      ),
      migratedHosts: [
        "web/src/views/assistant/Routines.tsx",
        "web/src/views/assistant/RoutinesAttentionSection.tsx",
      ],
    },
  ],
  "settings.directory-and-extension-placements": [
    protectedSurface("core/settings.directory"),
    surface("core/settings.extension-detail"),
    { ...surface("core/settings.web-shell"), entries: ["module/execution-pools/models.computers", "module/lark/connectors.lark"] },
    {
      ...items("core/settings.meeting-auto-join", "module/lark/meeting-auto-join"),
      migratedHosts: [
        "web/src/views/settings/integrations/FeishuBotSection.tsx",
        "web/src/views/settings/integrations/MeetingRules.tsx",
      ],
    },
    {
      ...items("core/settings.assistant-migration", "core/assistant-migration"),
      migratedHosts: ["web/src/views/settings-v2/AssistantPage.tsx"],
    },
  ],
  "settings.navigation-and-layout-editors": [
    protectedSurface("core/settings.navigation-editor"),
    protectedSurface("core/settings.appearance-editor"),
  ],
  "shell.desktop-and-spatial-chrome": [
    {
      ...items("core/shell.desktop-and-spatial-chrome", "core/shell.desktop-search", "core/shell.split-stage-presets"),
      migratedHosts: [
        "web/src/views/shell/overlays/MacChrome.tsx",
        "web/src/views/shell/overlays/SplitStage.tsx",
      ],
    },
    surface("core/shell.sidebar-peek"),
  ],
  "shell.overlays-panels-and-widget-surfaces": [
    surface("core/shell.side-panel"),
    {
      ...items("core/shell.side-workspace", "core/shell.side-workspace-new-tab"),
      migratedHosts: ["web/src/views/WorkspaceRow.tsx"],
    },
    surface("core/shell.split-stage"),
    surface("core/shell.assistant-tray"),
    surface("core/shell.usage-popover"),
    {
      ...items(
        "core/usage.popover",
        "core/usage.refresh",
        "core/usage.view-toggle",
        "core/usage.scale-toggle",
        "core/usage.pinned-bar",
        "core/usage.reset-timeline",
        "core/usage.unconnected",
      ),
      migratedHosts: ["web/src/views/UsagePopover.tsx"],
    },
    {
      ...items(
        "core/usage.task-outcomes",
        "core/usage.task-outcomes.filter-all",
        "core/usage.task-outcomes.filter-upgraded",
        "core/usage.task-outcomes.filter-unknown",
        "core/usage.task-outcomes.filter-open",
        "core/usage.task-outcomes.nature-filter",
        "core/usage.task-outcomes.type-filter",
        "core/usage.task-outcomes.open-detail",
        "core/usage.task-outcomes.project",
        "core/usage.task-outcomes.model",
        "core/usage.task-outcomes.sort",
        "core/usage.task-outcomes.focus",
        "core/usage.task-outcomes.search",
        "core/usage.task-outcomes.rework",
        "core/usage.task-outcomes.order",
        "core/usage.task-outcomes.reset",
        "core/usage.task-outcomes.original",
      ),
      migratedHosts: ["web/src/views/assistant/TaskOutcomesSection.tsx", "web/src/views/assistant/TaskDetailDialog.tsx"],
    },
    surface("core/shell.widget-surface"),
    protectedSurface("core/shell.navigation-and-connection"),
  ],
  "shell.search-and-command-palette": [
    items("core/shell.search-and-command-palette", "core/shell.palette-places", "core/shell.palette-files",
      "core/shell.palette-runtime-search", "core/shell.palette-ai-search", "core/shell.palette-shortcuts"),
  ],
  "tasks.board-toolbar-and-modes": [
    {
      ...items("core/tasks.board-toolbar", "core/tasks.board-find", "core/tasks.open-detail",
        managed("module/task-workspace/board-mode", "settings-labs.task_workspace_module_title",
          { category: "integrations", integrationSub: "builtin_module:task-workspace" }, "source_manager"),
        "module/task-workspace/panorama"),
      pendingEntries: [
        "module/task-workspace/select-workspace",
        "module/task-workspace/select-branch",
        "module/task-workspace/open-window",
      ],
      migratedHosts: [
        "web/src/views/tasks/TasksBasicPage.tsx",
        "web/src/views/tasks/TasksViewSwitcher.tsx",
        "web/src/views/assistant/TaskWorkspaceControls.tsx",
        "web/src/views/assistant/TaskWorkspace.tsx",
        "web/src/views/assistant/TaskPanel.tsx",
        "web/src/core/TasksSlots.tsx",
      ],
    },
    {
      ...items("core/tasks.direction-okr", "module/task-workspace/direction-okr"),
      migratedHosts: ["web/src/modules/task-workspace/direction-okr/DirectionOkrSlot.tsx"],
    },
    surface("core/tasks.board-content"),
  ],
  "tasks.detail-toolbar-and-handoff": [
    {
      ...items("core/tasks.detail-toolbar",
        "core/tasks.split", "core/tasks.merge", "core/tasks.parent", "core/tasks.subtask", "core/tasks.trace",
        "core/tasks.add-gate", "core/tasks.add-decision", "core/tasks.external-run",
        "core/tasks.done-check", "core/tasks.quiet", "core/tasks.refresh",
        "core/tasks.delete", "core/tasks.open-deliverables", "core/tasks.handoff", "core/tasks.watch-info",
        "core/tasks.role-pipeline", "core/tasks.story-diagram",
        "core/tasks.story-claim-link", "core/tasks.story-latest-claim", "core/tasks.story-recorded-claim",
        "core/tasks.story-reported-claim", "core/tasks.story-summary-change", "core/tasks.story-scene-change",
        "core/tasks.story-event-evidence", "core/tasks.story-history-events",
        "core/tasks.story-origin-event", "core/tasks.story-prior-decisions", "core/tasks.story-journey-body",
        "core/tasks.story-scene-journey", "core/tasks.story-shared-journey", "core/tasks.agent-steps"),
      migratedHosts: [
        "web/src/views/tasks/TaskDetailView.tsx",
        "web/src/views/tasks/TaskStoryDiagram.tsx",
        "web/src/views/tasks/TaskDetailHeaderContext.tsx",
        "web/src/views/assistant/TaskDeliverables.tsx",
        "web/src/views/assistant/Handoff.tsx",
        "web/src/views/assistant/TaskWatchInfo.tsx",
        "web/src/views/assistant/TaskStory.tsx",
        "web/src/core/TasksSlots.tsx",
      ],
    },
    { ...surface("core/tasks.detail-content"), entries: ["module/task-workspace/tasks.detail"] },
  ],
  "terminal.history-and-pane-actions": [
    {
      ...items("core/terminal.history-and-pane-actions", "core/terminal.new", "core/terminal.history", "core/terminal.rename-tab",
        "core/terminal.close-tab", "core/terminal.shortcuts", "core/terminal.wrap", "core/terminal.files",
        "core/terminal.settings", "core/terminal.reconnect", "core/terminal.pane-actions"),
      migratedHosts: [
        "web/src/views/terminal/TerminalPage.tsx",
        "web/src/views/terminal/ShellPage.tsx",
        "web/src/views/terminal/ShellTabs.tsx",
        "web/src/views/session/TerminalPanel.tsx",
        "web/src/views/session/terminal/PaneActions.tsx",
      ],
    },
    protectedSurface("core/terminal.active-pane"),
  ],
  "todos.detail-and-selection-actions": [
    items("core/todos.detail-and-selection-actions", "core/todos.set-stage", "core/todos.resend-ask",
      "module/personal-todos/complete", "module/personal-todos/someday"),
    surface("core/todos.detail"),
  ],
  "todos.list-board-and-calendar": [
    items("core/todos.list-board-and-calendar", "core/todos.calendar-all-day", "core/todos.calendar-visible-hours",
      "core/todos.timeline-toggle", "module/personal-todos/search", "module/personal-todos/board-view",
      "module/personal-todos/rename-section", "module/personal-todos/remove-empty-section"),
    surface("core/todos.list-board-calendar-content"),
  ],
  "web-and-document-preview.toolbar": [
    {
      ...items("core/web-and-document-preview.toolbar", "core/web-and-document-preview.copy-link",
        "core/web-and-document-preview.open-tab", "core/web-and-document-preview.reload",
        "core/web-and-document-preview.outline", "core/web-and-document-preview.comments"),
      migratedHosts: ["web/src/views/link/LinkPanel.tsx"],
      pendingEntries: ["core/web-and-document-preview.summarize"],
    },
    surface("core/web-and-document-preview.content"),
  ],
} as const satisfies Record<string, readonly [Region, ...Region[]]>;

export type WebUIPlacementInventoryID = keyof typeof WEB_UI_PLACEMENT_REGISTRY;
export type WebUIPlacementRegion = (typeof WEB_UI_PLACEMENT_REGISTRY)[WebUIPlacementInventoryID][number];
export type WebUIPlacementRegionID = WebUIPlacementRegion["id"];
type WebUIPlacementEntry =
  | Extract<WebUIPlacementRegion, { entries: readonly Entry[] }>["entries"][number]
  | Extract<WebUIPlacementRegion, { pendingEntries: readonly Entry[] }>["pendingEntries"][number];
export type WebUIPlacementEntryID = Exclude<WebUIPlacementEntry, ManagedEntry> | Extract<WebUIPlacementEntry, ManagedEntry>["id"];
