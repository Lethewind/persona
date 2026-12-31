package uiplacementscatalog

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Chat region and entry IDs shared across server packages.
const (
	ConversationBotChats assistantwire.UIPlacementID       = "core/conversation.bot-chats"
	ConversationHeader   assistantwire.UIPlacementRegionID = "core/conversation.header"
	ConversationTasks    assistantwire.UIPlacementID       = "core/conversation.tasks"
	ConversationLocate   assistantwire.UIPlacementID       = "core/conversation.locate-in-sidebar"
	ConversationOverview assistantwire.UIPlacementID       = "core/conversation.session-overview"
	ConversationFiles    assistantwire.UIPlacementID       = "core/conversation.files"
	ConversationNewChat  assistantwire.UIPlacementID       = "core/conversation.new-chat"
	ConversationShare    assistantwire.UIPlacementID       = "core/conversation.share"
	ConversationFind     assistantwire.UIPlacementID       = "core/conversation.find"
	ConversationTopics   assistantwire.UIPlacementID       = "core/conversation.topics"
	ConversationTerminal assistantwire.UIPlacementID       = "core/conversation.terminal"
)

const (
	MessageFooter             assistantwire.UIPlacementRegionID = "core/message.footer"
	MessageCopy               assistantwire.UIPlacementID       = "core/message.copy"
	MessageFork               assistantwire.UIPlacementID       = "core/message.fork"
	MessageQuote              assistantwire.UIPlacementID       = "core/message.quote"
	MessageEdit               assistantwire.UIPlacementID       = "core/message.edit"
	MessageBackgroundActivity assistantwire.UIPlacementID       = "core/message.background-activity"
	MessageProcessBlocks      assistantwire.UIPlacementRegionID = "core/message.process-blocks"
)

func webHeaderReleasedOrder(includeChatWidth bool) []assistantwire.UIPlacementID {
	// Matches BUNDLED_HEADER_ORDER in web/src/views/chat/conversation-header-placements.ts:
	// locate, overview, files, new-chat precede tasks; chat-width is web:regular only.
	order := []assistantwire.UIPlacementID{
		ConversationLocate,
		ConversationOverview,
		ConversationFiles,
		ConversationNewChat,
		ConversationTasks,
		ConversationShare,
		ConversationFind,
		"core/conversation.knowledge",
		"core/conversation.ask-on-side",
		"core/conversation.rename",
		"core/conversation.auto-rename",
		"core/conversation.export",
		"core/conversation.archive",
		ConversationTerminal,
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
	}
	if includeChatWidth {
		order = append(order, "core/conversation.chat-width")
	}
	return append(order, ConversationBotChats)
}

const composerActions assistantwire.UIPlacementRegionID = "core/composer.actions"

// composerWebOrder is the input row from left to right, then what waits in its menu.
func composerWebOrder() []assistantwire.UIPlacementID {
	return []assistantwire.UIPlacementID{
		"core/composer.open-attachments",
		"core/composer.permission-mode",
		"core/composer.status-workspace",
		"core/composer.model",
		"core/composer.context-meter",
		"module/voice/dictation",
		"core/composer.attach-local",
		"core/composer.attach-plan",
		"core/composer.reference-file",
		"core/composer.reference-session",
		"core/composer.reference-skill",
		"core/composer.follow-up-mode",
	}
}

func chatRegionDecls() []regionDecl {
	return []regionDecl{
		{
			id: ConversationHeader, domain: "chat", countRule: CountRuleOverflow, globalLimit: limitPtr(4),
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact": webHeaderReleasedOrder(false),
				"web:regular": webHeaderReleasedOrder(true),
				"ios:compact": {
					ConversationOverview, ConversationNewChat, ConversationShare,
					ConversationFiles, "core/conversation.rename", ConversationTerminal,
					"core/conversation.knowledge", ConversationFind,
					"core/conversation.context-details", "core/conversation.run-history",
				},
				"ios:regular": {
					ConversationOverview, ConversationShare, ConversationFiles,
					"core/conversation.rename", ConversationTerminal, "core/conversation.knowledge",
					ConversationFind, "core/conversation.context-details",
				},
				"harmony:compact": {
					ConversationNewChat, ConversationShare, "core/conversation.ask-on-side",
					"core/conversation.export", ConversationTopics, ConversationFiles, ConversationTerminal,
					"core/conversation.pin", "core/conversation.delete", "core/conversation.background-activity",
					"core/conversation.developer-share",
				},
			},
			entries: []entryDecl{
				webEntry(ConversationTasks, pinned).recAt("compact", more).webVariant("icon"),
				webEntry(ConversationLocate, pinned).recAt("compact", more).webVariant("icon"),
				hostedEntry(ConversationOverview, pinned, "web", "android", "ios").
					recAt("compact", more).releasedAt("web:compact", pinned).
					recAt("android:regular", more).recAt("ios:compact", pinned).webVariant("icon"),
				hostedEntry(ConversationFiles, pinned, "web", "android", "ios").
					recAt("compact", more).
					recAt("android:regular", more).
					recAt("harmony:compact", more, "harmony").
					recAt("ios:regular", more).webVariant("icon"),
				hostedEntry(ConversationNewChat, pinned, "web", "android", "harmony").
					recAt("compact", more).web("web:regular", hidden).
					recAt("android:compact", pinned).
					recAt("harmony:compact", pinned).
					recAt("ios:compact", pinned, "ios").webVariant("icon"),
				hostedEntry(ConversationShare, more, "web", "android", "harmony", "ios"),
				hostedEntry(ConversationFind, more, "web", "android").
					recAt("ios:compact", hidden, "ios").
					scopePreAdoption("ios:compact", more).
					recAt("ios:regular", hidden, "ios").
					scopePreAdoption("ios:regular", more),
				scopedOnlyEntry("core/conversation.context-details", "ios:regular", hidden, "ios").
					recAt("ios:compact", hidden, "ios").
					scopePreAdoption("ios:compact", more).
					scopePreAdoption("ios:regular", more).
					// Android reads the same leaf from the conversation status sheet (#45619); it is not in the
					// Android header row, but shares the catalog region and the pre-adoption `more` mount.
					recAt("android:compact", hidden, "android").
					recAt("android:regular", hidden, "android").
					hostPreAdoption("android", more),
				hostedEntry("core/conversation.knowledge", more, "web", "android", "ios"),
				scopedOnlyEntry("core/conversation.run-history", "ios:compact", hidden, "ios"),
				hostedEntry("core/conversation.ask-on-side", more, "web", "harmony"),
				hostedEntry("core/conversation.rename", more, "web", "android", "ios"),
				webEntry("core/conversation.auto-rename", hidden),
				hostedEntry("core/conversation.export", more, "web", "harmony"),
				webEntry("core/conversation.archive", more),
				hostedEntry(ConversationTopics, more, "android", "harmony").recAtBoth("android", pinned),
				hostedEntry(ConversationTerminal, more, "web", "android", "ios", "macos").
					recAt("harmony:compact", more, "harmony").
					recAt("macos:regular", pinned).webVariant("icon"),
				webEntry("core/conversation.compact", more),
				webEntry("core/conversation.new-segment", more),
				webEntry("core/conversation.clear", more),
				webEntry("core/conversation.new-main", more),
				webEntry("core/conversation.pin", more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				webEntry("core/conversation.group", hidden),
				webEntry("core/conversation.mute", more),
				hostedEntry("core/conversation.git", more, "web", "android").web("web:regular", hidden).
					recAtBoth("android", hidden).hostPreAdoption("android", more),
				webEntry("core/conversation.review-changes", more),
				webEntry("core/conversation.copy-session-id", more).web("web:regular", hidden),
				webEntry("core/conversation.delete", more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				webEntry("core/conversation.move-direction", more),
				hostedEntry("core/conversation.background-activity", more, "web", "android", "harmony").
					recAtBoth("android", hidden).hostPreAdoption("android", more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/conversation.developer-share", hidden, "harmony").
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				webEntry("core/conversation.direction-handoff", hidden),
				webEntry("core/conversation.rewind-list", hidden),
				webEntry("core/conversation.extension-panels", hidden),
				scopedOnlyEntry("core/conversation.chat-width", "web:regular", hidden, "web"),
				hostedEntry(ConversationBotChats, hidden, "web", "android"),
			},
		},
		{
			id: "core/conversation.header-actions", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.team", hidden).webFixedMount(pinned),
				iosAdopted(webEntry("core/conversation.screen", hidden).webFixedMount(pinned).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned), more),
				webEntry("core/conversation.open-spatial", hidden).webFixedMount(pinned),
				webEntry("core/conversation.terminal-switch", hidden).webFixedMount(pinned),
				webEntry("core/conversation.takeover-button", hidden).webFixedMount(pinned),
				webEntry("core/conversation.space-actions", hidden).webFixedMount(pinned),
				webEntry("core/conversation.module-actions", hidden).webFixedMount(pinned),
				webEntry("core/conversation.panel-open-page", hidden).webFixedMount(pinned),
				webEntry("core/conversation.panel-beside", hidden).webFixedMount(pinned),
				webEntry("core/conversation.panel-lead", hidden).webFixedMount(pinned),
			},
		},
		{
			id: "core/conversation.header-overflow", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.panel-open-window", hidden).webFixedMount(more),
				iosAdopted(webEntry("core/conversation.panel-remove-task", hidden).webFixedMount(more), more),
				iosAdopted(hostedEntry("core/conversation.botmux-display-mode", hidden, "ios"), more),
				webEntry("core/conversation.mark-read", hidden).webFixedMount(more),
				webEntry("core/conversation.space-agents", hidden).webFixedMount(more),
				webEntry("core/conversation.assistant-profile", hidden).webFixedMount(more),
				webEntry("core/conversation.assistant-info-copy", hidden).webFixedMount(more),
				webEntry("core/conversation.manage-reviews", hidden).webFixedMount(more),
				hostedEntry("core/conversation.todo-detail", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				webEntry("core/conversation.link-todo", hidden).webFixedMount(more),
				webEntry("core/conversation.relink-todo", hidden).webFixedMount(more),
				webEntry("core/conversation.unlink-todo", hidden).webFixedMount(more),
				hostedEntry("core/conversation.attach-live", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				hostedEntry("core/conversation.side-sessions", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				hostedEntry("core/conversation.resume-terminal", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				hostedEntry("core/conversation.take-over", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				hostedEntry("core/conversation.continue-takeover", hidden, "web", "android").webFixedMount(more).hostPreAdoption("android", more),
				hostedEntry("core/conversation.review-session", hidden, "web", "android", "harmony").
					webFixedMount(more).hostPreAdoption("android", more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/conversation.review-session-with", hidden, "web", "android", "harmony").
					webFixedMount(more).hostPreAdoption("android", more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				// Android-only pre-adoption bindings for menu actions that shipped before governance (#45619).
				// The native host keeps them visible until the binding is accepted.
				hostedEntry("core/conversation.peers", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/conversation.fork-session", hidden, "android").hostPreAdoption("android", more),
				webEntry("core/conversation.compare-runs", hidden).webFixedMount(more),
				webEntry("core/conversation.preview", hidden).webFixedMount(more),
				webEntry("core/conversation.open-in-lark", hidden).webFixedMount(more),
				webEntry("core/conversation.important-turns", hidden).webFixedMount(more),
				webEntry("core/conversation.session-info", hidden).webFixedMount(more),
				webEntry("core/conversation.rename-space", hidden).webFixedMount(more),
				webEntry("core/conversation.copy-folder", hidden).webFixedMount(more),
				webEntry("core/conversation.copy-resume-command", hidden).webFixedMount(more),
				webEntry("core/conversation.restore", hidden).webFixedMount(more),
				webEntry("core/conversation.close", hidden).webFixedMount(more),
				webEntry("core/conversation.project", hidden).webFixedMount(more),
				webEntry("core/conversation.back-to-main", hidden).webFixedMount(more),
				webEntry("core/conversation.mark-seen", hidden).webFixedMount(more),
			},
		},
		{
			id: "core/conversation.chrome", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.nav-rail", pinned),
				webEntry("core/conversation.relation-bar", pinned),
				webEntry("core/conversation.topics-bar", pinned),
				webEntry("core/conversation.pinned-anchor-bar", pinned),
				iosAdopted(webEntry("core/conversation.goal-bar", pinned), pinned),
				webEntry("core/conversation.running-status-bar", pinned),
				webEntry("core/conversation.queue-strip", pinned),
				webEntry("core/conversation.question-outline", hidden),
			},
		},
		{
			id: "core/conversation.nav-rail-bucket", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.nav-rail-bucket-jump", pinned),
				webEntry("core/conversation.nav-rail-bucket-retry", pinned),
			},
		},
		{
			id: "core/conversation.checkpoint-fork", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.checkpoint-fork-adopt", hidden).webPreAdoptionMount(pinned),
				webEntry("core/conversation.checkpoint-fork-discard", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/conversation.rewind", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.rewind-turn", hidden),
			},
		},
		{
			id: "core/conversation.compact-window", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.compact-window-override", hidden),
				webEntry("core/conversation.compact-window-apply-global", hidden),
			},
		},
		{
			id: "core/conversation.background-drawer", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.background-mark-seen", hidden).webPreAdoptionMount(pinned),
				webEntry("core/conversation.background-open-routines", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			// The "View output" action on each waiting task row in the queue panel (#45619). The copy-command
			// button beside it is an atomic copy operation and is not a placement entry.
			id: "core/conversation.queue-wait", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.queue-view-output", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/model.agy-accounts", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/model.agy-manage-accounts", hidden, "web", "ios").
					webPreAdoptionMount(pinned).
					hostPreAdoption("ios", pinned),
			},
		},
		{
			id: "core/conversation.task-tray", domain: "chat", countRule: CountRuleTruncate,
			entries: []entryDecl{
				webEntry("core/conversation.task-tray-bar", pinned),
				webEntry("core/conversation.task-tray-needs", pinned),
				webEntry("core/conversation.task-tray-running", pinned),
				webEntry("core/conversation.task-tray-verify", pinned),
				webEntry("core/conversation.task-tray-parked", pinned).webBoth(hidden),
				webEntry("core/conversation.task-tray-review", pinned),
				webEntry("core/conversation.task-tray-finished", pinned).webBoth(hidden),
				webEntry("core/conversation.task-tray-wrapup", pinned).webBoth(hidden),
				webEntry("core/conversation.task-tray-summary", pinned).webBoth(hidden),
				webEntry("core/conversation.decision-reply-images", hidden),
			},
		},
		{
			id: MessageFooter, domain: "chat", countRule: CountRuleOverflow,
			webOrder: []assistantwire.UIPlacementID{
				"core/message.copy",
				"core/message.fork",
				"core/message.quote",
				"core/message.translate",
				"core/message.turn-usage",
				"core/message.edit",
				"core/message.scroll-to-top",
				"core/message.star",
				"core/message.pin",
				"core/message.forward",
				"core/message.share-image",
				"core/message.use-as-context",
				"core/message.save-as-prompt",
				"core/message.select-text",
				"core/message.rewind-conversation",
				"core/message.rewind-code",
				"core/message.rewind-fork",
				"core/message.delete",
				"core/message.add-to-outline",
				"core/message.react",
			},
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": {
					MessageCopy, "core/message.translate", "core/message.select-text", MessageQuote,
					"core/message.forward", "core/message.share-image", "core/message.star", "core/message.react",
					"core/message.use-as-context", MessageEdit, MessageFork, "core/message.rewind-conversation",
					"core/message.rewind-code", "core/message.delete", "core/message.turn-usage",
					"core/message.select-messages", "core/message.export-image",
				},
				"android:regular": {
					MessageCopy, "core/message.translate", "core/message.select-text", MessageQuote,
					"core/message.forward", "core/message.share-image", "core/message.star", "core/message.react",
					"core/message.use-as-context", MessageEdit, MessageFork, "core/message.rewind-conversation",
					"core/message.rewind-code", "core/message.delete", "core/message.turn-usage",
					"core/message.select-messages", "core/message.export-image",
				},
				"harmony:compact": {
					MessageCopy, "core/message.use-as-context", "core/message.ask-on-side", "core/message.send-to-main",
					"core/message.translate", "core/message.select-text", MessageQuote, MessageEdit,
					"core/message.forward", "core/message.star", MessageFork, "core/message.rewind-conversation",
					"core/message.rewind-code", "core/message.turn-usage", "core/message.react",
				},
				"harmony:regular": {
					MessageCopy, "core/message.use-as-context", "core/message.ask-on-side", "core/message.send-to-main",
					"core/message.translate", "core/message.select-text", MessageQuote, MessageEdit,
					"core/message.forward", "core/message.star", MessageFork, "core/message.rewind-conversation",
					"core/message.rewind-code", "core/message.turn-usage", "core/message.react",
				},
				"ios:compact": {
					MessageCopy, "core/message.select-text", MessageQuote, "core/message.forward",
					"core/message.share-image", "core/message.translate", "core/message.turn-usage",
					MessageEdit, "core/message.rewind-conversation", "core/message.rewind-code",
					MessageFork, "core/message.star", "core/message.delete", "core/message.select-messages",
					"core/message.react",
				},
				"ios:regular": {
					MessageCopy, "core/message.select-text", MessageQuote, "core/message.forward",
					"core/message.share-image", "core/message.translate", "core/message.turn-usage",
					MessageEdit, "core/message.rewind-conversation", "core/message.rewind-code",
					MessageFork, "core/message.star", "core/message.delete", "core/message.select-messages",
					"core/message.react",
				},
			},
			entries: []entryDecl{
				hostedEntry(MessageCopy, pinned, "web", "android", "harmony", "ios").recAtBoth("harmony", more).recAtBoth("ios", more),
				hostedEntry(MessageFork, pinned, "web", "android", "harmony", "ios").recAtBoth("harmony", more).recAtBoth("ios", more),
				hostedEntry(MessageQuote, pinned, "web", "android", "harmony", "ios").recAtBoth("harmony", more).recAtBoth("ios", more),
				hostedEntry("core/message.translate", pinned, "web", "android", "harmony", "ios").recAtBoth("android", hidden),
				hostedEntry("core/message.turn-usage", pinned, "web", "android", "harmony", "ios").webVariant("compact"),
				webEntry("core/message.pin", more),
				hostedEntry("core/message.forward", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/message.share-image", more, "web", "android", "ios"),
				hostedEntry("core/message.star", more, "web", "android", "harmony", "ios"),
				webEntry("core/message.save-as-prompt", more),
				hostedEntry(MessageEdit, pinned, "web", "android", "harmony", "ios").recAtBoth("harmony", more).recAtBoth("ios", more),
				hostedEntry("core/message.select-text", more, "web", "android", "harmony", "ios"),
				webEntry("core/message.scroll-to-top", pinned),
				hostedEntry("core/message.use-as-context", more, "web", "android", "harmony"),
				hostedEntry("core/message.rewind-conversation", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/message.rewind-code", more, "web", "android", "harmony", "ios"),
				webEntry("core/message.rewind-fork", hidden),
				webEntry("core/message.add-to-outline", hidden),
				hostedEntry("core/message.react", hidden, "web", "android", "ios").
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/message.delete", more, "web", "android", "ios"),
				hostedEntry("core/message.select-messages", hidden, "android", "ios").hostPreAdoption("ios", more),
				hostedEntry("core/message.export-image", hidden, "android"),
				hostedEntry("core/message.ask-on-side", hidden, "harmony").hostPreAdoption("harmony", more),
				hostedEntry("core/message.send-to-main", hidden, "harmony").hostPreAdoption("harmony", more),
			},
		},
		{
			id: "core/message.more", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/message.read-side-threads", hidden).webMounts(map[string]MountState{
					"desktop": mountState(more), "context": mountState(more), "side": mountState(more),
				}),
				webEntry("core/message.send-to-parent", hidden).webMounts(map[string]MountState{
					"desktop": mountState(pinned), "context": mountState(more), "side": mountState(more),
				}),
				webEntry("core/message.promote-side-question", hidden).webMounts(map[string]MountState{
					"desktop": mountState(pinned), "context": mountState(hidden), "side": mountState(hidden),
				}),
				webEntry("core/message.publish-review", hidden).webMounts(map[string]MountState{
					"desktop": mountState(more), "context": mountState(more), "side": mountState(more),
				}),
				webEntry("core/message.pick-for-forward", hidden).webMounts(map[string]MountState{
					"desktop": mountState(hidden), "context": mountState(more), "side": mountState(hidden),
				}),
			},
		},
		{
			id: MessageProcessBlocks, domain: "chat", countRule: CountRuleNone,
			orderGroups: [][]assistantwire.UIPlacementID{
				{
					"core/message.turn-memory",
					"core/message.thinking-block",
					"core/message.work-steps",
					"core/message.answer-body",
					"core/message.turn-sources",
					"core/message.turn-changes",
				},
			},
			entries: []entryDecl{
				hostedEntry(MessageBackgroundActivity, hidden, "web", "ios", "macos", "android", "harmony"),
				webEntry("core/message.turn-memory", hidden),
				hostedEntry("core/message.thinking-block", pinned, "web", "ios"),
				hostedEntry("core/message.work-steps", pinned, "web", "ios"),
				hostedEntry("core/message.answer-body", pinned, "web", "ios", "macos").withVisibilityLocked(),
				webEntry("core/message.turn-sources", pinned),
				hostedEntry("core/message.turn-changes", pinned, "web", "ios"),
			},
		},
		{
			id: "core/message.selection-toolbar", domain: "chat", countRule: CountRuleTruncate,
			entries: []entryDecl{
				webEntry("core/message.selection-copy", pinned),
				webEntry("core/message.selection-share", pinned),
				webEntry("core/message.selection-translate", pinned),
				webEntry("core/message.selection-ask-on-side", pinned),
				webEntry("core/message.selection-add-image", pinned).webBoth(hidden),
			},
		},
		{
			id: "core/link-routing", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/link-routing.choose-machine", hidden),
				webEntry("core/link-routing.remember-rule", hidden),
			},
		},
		{
			id: composerActions, domain: "chat", countRule: CountRuleOverflow,
			webOrder: composerWebOrder(),
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": {
					"core/composer.open-attachments", "core/composer.attach-local", "core/composer.reference-file",
					"core/composer.reference-session", "core/composer.expand", "core/composer.model",
					"module/voice/dictation", "core/composer.permission-mode", "module/voice/call",
				},
				"android:regular": {
					"core/composer.open-attachments", "core/composer.attach-local", "core/composer.reference-file",
					"core/composer.reference-session", "core/composer.expand", "core/composer.model",
					"module/voice/dictation", "core/composer.permission-mode", "module/voice/call",
				},
				"harmony:compact": {
					"core/composer.open-attachments", "core/composer.attach-local",
					"core/composer.reference-knowledge", "core/composer.reference-todo",
					"core/composer.reference-inbox", "core/composer.ask-on-side", "core/composer.mention",
					"core/composer.reference-file", "core/composer.reference-session",
					"core/composer.model", "module/voice/dictation", "core/composer.expand",
					"core/composer.pin-conversation-model",
				},
				"harmony:regular": {
					"core/composer.open-attachments", "core/composer.attach-local",
					"core/composer.reference-knowledge", "core/composer.reference-todo",
					"core/composer.reference-inbox", "core/composer.ask-on-side", "core/composer.mention",
					"core/composer.reference-file", "core/composer.reference-session",
					"core/composer.model", "module/voice/dictation", "core/composer.expand",
					"core/composer.pin-conversation-model",
				},
				"ios:compact": {
					"core/composer.open-attachments", "core/composer.model", "module/voice/dictation",
					"core/composer.expand", "core/composer.attach-local", "core/composer.camera",
					"core/composer.scan-document", "module/glasses/photo",
					"core/composer.reference-file", "core/composer.reference-session",
					"core/composer.reference-knowledge", "core/composer.reference-todo",
					"core/composer.reference-inbox", "core/composer.extension-prompts",
					"module/voice/call", "core/composer.pin-conversation-model",
				},
				"ios:regular": {
					"core/composer.open-attachments", "core/composer.model", "module/voice/dictation",
					"core/composer.expand", "core/composer.attach-local", "core/composer.camera",
					"core/composer.scan-document", "module/glasses/photo",
					"core/composer.reference-file", "core/composer.reference-session",
					"core/composer.reference-knowledge", "core/composer.reference-todo",
					"core/composer.reference-inbox", "core/composer.extension-prompts",
					"module/voice/call", "core/composer.pin-conversation-model",
				},
			},
			entries: []entryDecl{
				hostedEntry("core/composer.open-attachments", pinned, "web", "android", "harmony", "ios").webSlot("in-composer-left"),
				hostedEntry("core/composer.model", pinned, "web", "android", "harmony", "ios").webSlot("in-composer-right").webVariant("model").mobileVariant("full"),
				hostedEntry("module/voice/dictation", pinned, "web", "android", "harmony", "ios").webSlot("in-composer-right"),
				webEntry("core/composer.context-meter", pinned).webSlot("in-composer-right").webVariant("ring"),
				hostedEntry("core/composer.expand", pinned, "android", "harmony", "ios"),
				hostedEntry("core/composer.attach-local", more, "web", "android", "harmony", "ios").webSlot("in-composer-right"),
				webEntry("core/composer.attach-plan", more).webSlot("in-composer-right"),
				hostedEntry("core/composer.reference-file", more, "web", "android", "harmony", "ios").webSlot("in-composer-right"),
				hostedEntry("core/composer.reference-session", more, "web", "android", "harmony", "ios").webSlot("in-composer-right"),
				webEntry("core/composer.reference-skill", more).webSlot("in-composer-right"),
				hostedEntry("core/composer.permission-mode", pinned, "web", "android").
					webSlot("in-composer-left").webVariant("label").
					recAtBoth("android", hidden).hostPreAdoption("android", pinned),
				webEntry("core/composer.follow-up-mode", hidden).webSlot("in-composer-right"),
				hostedEntry("core/composer.reference-knowledge", hidden, "harmony", "ios").hostPreAdoption("harmony", more).hostPreAdoption("ios", more),
				hostedEntry("core/composer.reference-todo", hidden, "harmony", "ios").hostPreAdoption("harmony", more).hostPreAdoption("ios", more),
				hostedEntry("core/composer.reference-inbox", hidden, "harmony", "ios").hostPreAdoption("harmony", more).hostPreAdoption("ios", more),
				hostedEntry("core/composer.ask-on-side", hidden, "harmony").hostPreAdoption("harmony", more),
				hostedEntry("core/composer.mention", hidden, "harmony").hostPreAdoption("harmony", more),
				hostedEntry("core/composer.camera", hidden, "ios").hostPreAdoption("ios", more),
				hostedEntry("core/composer.scan-document", hidden, "ios").hostPreAdoption("ios", more),
				hostedEntry("module/glasses/photo", hidden, "ios").hostPreAdoption("ios", more),
				hostedEntry("core/composer.extension-prompts", hidden, "ios").hostPreAdoption("ios", more),
				hostedEntry("module/voice/call", hidden, "ios", "android").
					recAtBoth("android", hidden).hostPreAdoption("android", pinned).
					hostPreAdoption("ios", pinned),
				hostedEntry("core/composer.pin-conversation-model", hidden, "ios", "harmony").
					hostPreAdoption("ios", pinned).hostPreAdoption("harmony", pinned),
			},
		},
		{
			id: "core/composer.draft-tools", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/composer.draft-preview", hidden),
			},
		},
		{
			// In composer-layout/resolve.ts, module/voice/call overflows into the composer "more" menu when set to more.
			id: "core/composer.trailing-actions", domain: "chat", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("module/voice/call", hidden).webSlot("in-composer-right").webFixedMount(pinned),
				webEntry("core/composer.quota-ring", hidden).webFixedMount(pinned),
			},
		},
		{
			id: "core/composer.attachments-menu", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/composer.reference-role", hidden).webFixedMount(more),
				webEntry("core/composer.reference-workspace", hidden).webFixedMount(more),
				webEntry("core/composer.reference-direction", hidden).webFixedMount(more),
				webEntry("core/composer.reference-repository", hidden).webFixedMount(more),
			},
		},
		{
			// Matches Web runtime composer-layout/resolve.ts (verified 600/600 parity with overflow).
			id: "core/composer.status-bar", domain: "chat", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/composer.status-source", pinned).webBoth(hidden).webSlot("bottom-bar").webVariant("label"),
				webEntry("core/composer.status-workspace", pinned).webSlot("in-composer-left").webVariant("branch"),
				webEntry("core/composer.status-quota", pinned).webBoth(hidden).webSlot("bottom-bar").webVariant("summary"),
			},
		},
	}
}

// BuildPresentationRecommendation constructs the negotiated entry-presentation catalog from a hub-public
// recommendation. Callers pass the composer normalization callbacks so uiplacementscatalog remains a pure
// library without importing uiplacementsadapt.
func BuildPresentationRecommendation(
	public assistantwire.UIPlacementRecommendation,
	composerSlots bool,
	composerBaseline func([]assistantwire.UIPlacementBucket) []assistantwire.UIPlacementBucket,
	canonicalComposerSlots func([]assistantwire.UIPlacementBucket) []assistantwire.UIPlacementBucket,
) assistantwire.UIPlacementRecommendation {
	rec := assistantwire.UIPlacementRecommendation{
		Baseline:      composerBaseline(public.Baseline),
		IndentChoices: NavigationIndentChoices(),
		Presets:       public.Presets,
	}
	if composerSlots {
		rec.Presets = slices.Clone(public.Presets)
		for i := range rec.Presets {
			rec.Presets[i].Overrides = canonicalComposerSlots(rec.Presets[i].Overrides)
		}
	}
	menu := []assistantwire.UIPlacementVisibility{pinned, more, hidden}
	toggle := []assistantwire.UIPlacementVisibility{pinned, hidden}
	docks := []assistantwire.UIPlacementSlotID{"in-composer", "bottom-bar"}
	if composerSlots {
		docks = []assistantwire.UIPlacementSlotID{"in-composer-left", "in-composer-right", "bottom-bar"}
	}
	// A region can already hold what Web recommends at this width. Its entries gain their place and form there.
	bucketAt := func(scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) *assistantwire.UIPlacementBucket {
		at := slices.IndexFunc(rec.Baseline, func(bucket assistantwire.UIPlacementBucket) bool {
			return bucket.Scope == scope && bucket.RegionID == region
		})
		if at < 0 {
			at = len(rec.Baseline)
			rec.Baseline = append(rec.Baseline, assistantwire.UIPlacementBucket{Scope: scope, RegionID: region})
		}
		return &rec.Baseline[at]
	}
	add := func(scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID, slot assistantwire.UIPlacementSlotID,
		visibilities []assistantwire.UIPlacementVisibility, variants ...assistantwire.UIPlacementEntryVariantID) {
		defaults := bucketAt(scope, region)
		defaults.Entries = slices.Clone(defaults.Entries) // public still holds these
		at := slices.IndexFunc(defaults.Entries, func(entry assistantwire.UIPlacementEntry) bool { return entry.ID == id })
		if at < 0 {
			at = len(defaults.Entries)
			defaults.Entries = append(defaults.Entries, assistantwire.UIPlacementEntry{ID: id})
		}
		defaults.Entries[at].Slot = slot
		if len(variants) != 0 {
			defaults.Entries[at].Variant = variants[0]
		}
		choice := assistantwire.UIPlacementEntryChoices{
			Scope: scope, RegionID: region, ID: id,
			Variants: slices.Clone(variants), Visibilities: visibilities,
		}
		if choice.Variants == nil {
			choice.Variants = []assistantwire.UIPlacementEntryVariantID{}
		}
		if slot != "" {
			choice.Slots = docks
		}
		rec.EntryChoices = append(rec.EntryChoices, choice)
	}
	sidebarVariants := []assistantwire.UIPlacementVariantID{"default", "compact", "three-column"}
	for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
		rec.VariantChoices = append(rec.VariantChoices, assistantwire.UIPlacementVariantChoices{
			Scope:    scope,
			RegionID: "core/navigation.sidebar-conversations",
			Variants: sidebarVariants,
		})
		bucketAt(scope, composerActions).Order = composerWebOrder()
		if composerSlots {
			add(scope, composerActions, "core/composer.open-attachments", "in-composer-left", menu)
			add(scope, composerActions, "core/composer.model", "in-composer-right", menu, "model", "full", "compact")
			add(scope, composerActions, "module/voice/dictation", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.context-meter", "in-composer-right", menu, "ring", "bar", "percent")
			add(scope, composerActions, "core/composer.attach-local", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.attach-plan", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.reference-file", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.reference-session", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.reference-skill", "in-composer-right", menu)
			add(scope, composerActions, "core/composer.status-quota", "bottom-bar", menu, "summary", "percent")
			add(scope, composerActions, "core/composer.status-workspace", "in-composer-left", menu, "branch", "workspace-branch", "compact")
			add(scope, composerActions, "core/composer.status-source", "bottom-bar", menu, "label", "icon")
			add(scope, composerActions, "core/composer.permission-mode", "in-composer-left", menu, "label", "compact")
			add(scope, composerActions, "core/composer.follow-up-mode", "in-composer-right", menu)
			add(scope, "core/composer.trailing-actions", "module/voice/call", "in-composer-right", menu)
			add(scope, "core/composer.trailing-actions", "core/composer.quota-ring", "", toggle)
		} else {
			add(scope, composerActions, "core/composer.context-meter", "in-composer", menu, "ring", "bar", "percent")
			add(scope, composerActions, "core/composer.model", "in-composer", menu, "model", "full", "compact")
			add(scope, composerActions, "core/composer.status-quota", "bottom-bar", menu, "summary", "percent")
			add(scope, composerActions, "core/composer.status-workspace", "in-composer", menu, "branch", "workspace-branch", "compact")
			add(scope, composerActions, "core/composer.status-source", "bottom-bar", menu, "label", "icon")
			add(scope, composerActions, "core/composer.permission-mode", "in-composer", menu, "label", "compact")
			add(scope, "core/composer.trailing-actions", "core/composer.quota-ring", "", toggle)
		}

		add(scope, MessageFooter, "core/message.turn-usage", "", menu, "compact", "summary")
		for _, id := range []assistantwire.UIPlacementID{
			ConversationTasks, ConversationLocate, ConversationOverview, ConversationFiles, ConversationNewChat, ConversationTerminal,
		} {
			add(scope, ConversationHeader, id, "", menu, "icon", "icon-label")
		}
		add(scope, "core/navigation.sidebar-header", "core/navigation.search-chats", "", toggle, "icon", "icon-label")
		add(scope, "core/navigation.sidebar-header", "core/navigation.open-split", "", toggle, "icon", "icon-label")
		add(scope, "core/navigation.sidebar-header", "core/navigation.theme", "", menu, "icon", "icon-label")
		add(scope, "core/navigation.sidebar-header", "core/navigation.fullscreen", "", menu, "icon", "icon-label")
		add(scope, "core/navigation.sidebar-footer", "core/navigation.sidebar-spaces", "", toggle, "icon-label", "icon", "icon-badge")
		add(scope, "core/navigation.sidebar-footer", "core/navigation.sidebar-usage", "", toggle, "summary", "compact", "icon")
	}
	harmonySidebarVariants := []assistantwire.UIPlacementVariantID{"default", "three-column"}
	for _, scope := range []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"} {
		rec.VariantChoices = append(rec.VariantChoices, assistantwire.UIPlacementVariantChoices{
			Scope:    scope,
			RegionID: "core/navigation.sidebar-conversations",
			Variants: harmonySidebarVariants,
		})
	}
	for _, scope := range []assistantwire.UIPlacementScope{
		"android:compact", "android:regular", "harmony:compact", "harmony:regular", "ios:compact", "ios:regular",
	} {
		rec.EntryChoices = append(rec.EntryChoices, assistantwire.UIPlacementEntryChoices{
			Scope: scope, RegionID: composerActions, ID: "core/composer.model",
			Variants:     []assistantwire.UIPlacementEntryVariantID{"full", "compact"},
			Visibilities: menu,
		})
	}
	rec.EntryChoices = append(rec.EntryChoices, BackgroundActivityChoice())
	return WithDigest(rec)
}
