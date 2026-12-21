package uiplacementshttp

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ConversationHeader carries the registered optional conversation actions.
const ConversationHeader assistantwire.UIPlacementRegionID = "core/conversation.header"

// ConversationTasks is the stable ID shared with the Web header.
const ConversationTasks assistantwire.UIPlacementID = "core/conversation.tasks"

const (
	conversationLocate   assistantwire.UIPlacementID = "core/conversation.locate-in-sidebar"
	conversationOverview assistantwire.UIPlacementID = "core/conversation.session-overview"
	conversationFiles    assistantwire.UIPlacementID = "core/conversation.files"
	conversationNewChat  assistantwire.UIPlacementID = "core/conversation.new-chat"
	conversationShare    assistantwire.UIPlacementID = "core/conversation.share"
	conversationFind     assistantwire.UIPlacementID = "core/conversation.find"
	conversationTopics   assistantwire.UIPlacementID = "core/conversation.topics"
	conversationTerminal assistantwire.UIPlacementID = "core/conversation.terminal"
)

const (
	messageFooter assistantwire.UIPlacementRegionID = "core/message.footer"
	messageCopy   assistantwire.UIPlacementID       = "core/message.copy"
	messageFork   assistantwire.UIPlacementID       = "core/message.fork"
	messageQuote  assistantwire.UIPlacementID       = "core/message.quote"
	messageEdit   assistantwire.UIPlacementID       = "core/message.edit"
)

// messageBackgroundActivity is the unified non-user background-activity fold toggle (#36137). It is a two-state
// switch rather than the usual pinned/more/hidden menu: hidden folds background rounds into a compact row (the
// default, matching assistant.main_background_folded's unset/on default), pinned expands them in full. Its single
// truth is bridged to assistant.main_background_folded by background_activity_bridge.go.
const messageBackgroundActivity assistantwire.UIPlacementID = "core/message.background-activity"

// messageProcessBlocks is the region hosting the background-activity fold switch.
const messageProcessBlocks assistantwire.UIPlacementRegionID = "core/message.process-blocks"

func globalChatBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: ConversationHeader, Limit: new(4),
			Entries: []assistantwire.UIPlacementEntry{
				web(ConversationTasks, pinned),
				web(conversationLocate, pinned),
				hostedPlacement(conversationOverview, pinned, "web", "android", "ios"),
				hostedPlacement(conversationFiles, pinned, "web", "android", "ios"),
				hostedPlacement(conversationNewChat, pinned, "web", "android", "harmony"),
				hostedPlacement(conversationShare, more, "web", "android", "harmony", "ios"),
				hostedPlacement(conversationFind, more, "web", "android"),
				hostedPlacement("core/conversation.knowledge", more, "web", "android", "ios"),
				hostedPlacement("core/conversation.ask-on-side", more, "web", "harmony"),
				hostedPlacement("core/conversation.rename", more, "web", "android", "ios"),
				web("core/conversation.auto-rename", hidden),
				hostedPlacement("core/conversation.export", more, "web", "harmony"),
				web("core/conversation.archive", more),
				hostedPlacement(conversationTopics, more, "android", "harmony"),
				// Web places this menu entry alongside its independent terminal switch.
				hostedPlacement(conversationTerminal, more, "web", "android", "ios", "macos"),
				web("core/conversation.compact", more),
				web("core/conversation.new-segment", more),
				web("core/conversation.clear", more),
				web("core/conversation.new-main", more),
				web("core/conversation.pin", more),
				web("core/conversation.mute", more),
				web("core/conversation.git", more),
				web("core/conversation.review-changes", more),
				web("core/conversation.copy-session-id", more),
				web("core/conversation.delete", more),
				web("core/conversation.move-direction", more),
				web("core/conversation.background-activity", more),
				web("core/conversation.direction-handoff", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.header-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.team", hidden),
				web("core/conversation.screen", hidden),
				web("core/conversation.open-spatial", hidden),
				web("core/conversation.terminal-switch", hidden),
				web("core/conversation.takeover-button", hidden),
				web("core/conversation.space-actions", hidden),
				web("core/conversation.module-actions", hidden),
				web("core/conversation.panel-open-page", hidden),
				web("core/conversation.panel-beside", hidden),
				web("core/conversation.panel-lead", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.header-overflow",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.panel-open-window", hidden),
				web("core/conversation.panel-remove-task", hidden),
				web("core/conversation.mark-read", hidden),
				web("core/conversation.space-agents", hidden),
				web("core/conversation.assistant-profile", hidden),
				web("core/conversation.assistant-info-copy", hidden),
				web("core/conversation.manage-reviews", hidden),
				web("core/conversation.todo-detail", hidden),
				web("core/conversation.link-todo", hidden),
				web("core/conversation.relink-todo", hidden),
				web("core/conversation.unlink-todo", hidden),
				web("core/conversation.attach-live", hidden),
				web("core/conversation.side-sessions", hidden),
				web("core/conversation.resume-terminal", hidden),
				web("core/conversation.take-over", hidden),
				web("core/conversation.continue-takeover", hidden),
				web("core/conversation.review-session", hidden),
				web("core/conversation.review-session-with", hidden),
				web("core/conversation.compare-runs", hidden),
				web("core/conversation.preview", hidden),
				web("core/conversation.open-in-lark", hidden),
				web("core/conversation.important-turns", hidden),
				web("core/conversation.session-info", hidden),
				web("core/conversation.rename-space", hidden),
				web("core/conversation.copy-folder", hidden),
				web("core/conversation.copy-resume-command", hidden),
				web("core/conversation.restore", hidden),
				web("core/conversation.close", hidden),
				web("core/conversation.project", hidden),
				web("core/conversation.back-to-main", hidden),
				web("core/conversation.mark-seen", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.chrome",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.nav-rail", pinned),
				web("core/conversation.relation-bar", pinned),
				web("core/conversation.topics-bar", pinned),
				web("core/conversation.pinned-anchor-bar", pinned),
				web("core/conversation.goal-bar", pinned),
				web("core/conversation.running-status-bar", pinned),
				web("core/conversation.queue-strip", pinned),
			},
		},
		{
			// The checkpoint-fork candidate bar is itself gated by the beta
			// workspace_checkpoint_rewind capability. Its adopt/discard decisions are
			// new optional entries, so they default hidden and stay reachable on feeds
			// that predate the region (the Web projection preserves that exposure).
			Scope: "global", RegionID: "core/conversation.checkpoint-fork",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.checkpoint-fork-adopt", hidden),
				web("core/conversation.checkpoint-fork-discard", hidden),
			},
		},
		{
			// Detached background-activity drawer controls (#24004): opt-in behind
			// assistant.main_background_to_notifications and registered hidden by default.
			Scope: "global", RegionID: "core/conversation.background-drawer",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.background-mark-seen", hidden),
				web("core/conversation.background-open-routines", hidden),
			},
		},
		{
			// AGY multi-account picker: selecting an account is the essential model
			// path, while the shortcut to the machine account-management destination
			// is an optional entry that defaults hidden on Web and iOS.
			Scope: "global", RegionID: "core/model.agy-accounts",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/model.agy-manage-accounts", hidden, "web", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.task-tray",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.task-tray-bar", pinned),
				web("core/conversation.task-tray-needs", pinned),
				web("core/conversation.task-tray-running", pinned),
				web("core/conversation.task-tray-verify", pinned),
				web("core/conversation.task-tray-parked", pinned),
				web("core/conversation.task-tray-review", pinned),
				web("core/conversation.task-tray-finished", pinned),
				web("core/conversation.task-tray-wrapup", pinned),
				web("core/conversation.task-tray-summary", pinned),
			},
		},
		{
			Scope: "global", RegionID: messageFooter,
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(messageCopy, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement(messageFork, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement(messageQuote, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.translate", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.turn-usage", pinned, "web", "android", "harmony", "ios"),
				web("core/message.pin", more),
				hostedPlacement("core/message.forward", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.share-image", more, "web", "android", "ios"),
				hostedPlacement("core/message.star", more, "web", "android", "harmony", "ios"),
				web("core/message.save-as-prompt", more),
				hostedPlacement(messageEdit, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.select-text", more, "web", "android", "harmony", "ios"),
				web("core/message.scroll-to-top", pinned),
				hostedPlacement("core/message.use-as-context", more, "web", "android", "harmony"),
				hostedPlacement("core/message.rewind-conversation", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.rewind-code", more, "web", "android", "harmony", "ios"),
				web("core/message.rewind-fork", hidden),
				hostedPlacement("core/message.delete", more, "web", "android", "ios"),
				hostedPlacement("core/message.select-messages", hidden, "android", "ios"),
				hostedPlacement("core/message.export-image", hidden, "android"),
				hostedPlacement("core/message.ask-on-side", hidden, "harmony"),
				hostedPlacement("core/message.send-to-main", hidden, "harmony"),
			},
		},
		{
			Scope: "global", RegionID: "core/message.more",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/message.read-side-threads", hidden),
				web("core/message.send-to-parent", hidden),
				web("core/message.promote-side-question", hidden),
				web("core/message.publish-review", hidden),
				web("core/message.pick-for-forward", hidden),
			},
		},
		{
			Scope: "global", RegionID: messageProcessBlocks,
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(messageBackgroundActivity, hidden, "web", "ios", "macos", "android", "harmony"),
				hostedPlacement("core/message.thinking-block", pinned, "web", "ios"),
				hostedPlacement("core/message.work-steps", pinned, "web", "ios"),
				hostedPlacement("core/message.answer-body", pinned, "web", "ios", "macos"),
				web("core/message.turn-sources", pinned),
				hostedPlacement("core/message.turn-changes", pinned, "web", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/message.selection-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/message.selection-copy", pinned),
				web("core/message.selection-share", pinned),
				web("core/message.selection-translate", pinned),
				web("core/message.selection-ask-on-side", pinned),
				web("core/message.selection-add-image", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/composer.open-attachments", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/composer.model", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("module/voice/dictation", pinned, "web", "android", "harmony", "ios"),
				web("core/composer.context-meter", pinned),
				hostedPlacement("core/composer.expand", pinned, "android", "harmony", "ios"),
				hostedPlacement("core/composer.attach-local", more, "web", "android", "harmony", "ios"),
				web("core/composer.attach-plan", more),
				hostedPlacement("core/composer.reference-file", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/composer.reference-session", more, "web", "android", "harmony", "ios"),
				web("core/composer.reference-skill", more),
				web("core/composer.permission-mode", pinned),
				web("core/composer.follow-up-mode", hidden),
				hostedPlacement("core/composer.reference-knowledge", hidden, "harmony", "ios"),
				hostedPlacement("core/composer.reference-todo", hidden, "harmony", "ios"),
				hostedPlacement("core/composer.reference-inbox", hidden, "harmony", "ios"),
				hostedPlacement("core/composer.ask-on-side", hidden, "harmony"),
				hostedPlacement("core/composer.mention", hidden, "harmony"),
				hostedPlacement("core/composer.camera", hidden, "ios"),
				hostedPlacement("core/composer.scan-document", hidden, "ios"),
				hostedPlacement("module/glasses/photo", hidden, "ios"),
				hostedPlacement("core/composer.extension-prompts", hidden, "ios"),
				hostedPlacement("module/voice/call", hidden, "ios"),
				hostedPlacement("core/composer.pin-conversation-model", hidden, "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.trailing-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("module/voice/call", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.attachments-menu",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/composer.reference-role", hidden),
				web("core/composer.reference-workspace", hidden),
				web("core/composer.reference-direction", hidden),
				web("core/composer.reference-repository", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.status-bar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/composer.status-source", pinned),
				web("core/composer.status-workspace", pinned),
				web("core/composer.status-quota", pinned),
			},
		},
	}
}

// The first variant is the native fallback. Web-only defaults are recommendation leaves, not
// accepted bindings: opening settings or changing a single leaf never opts in the whole region.
func presentationRecommendation(public assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	const composerRegion = "core/composer.actions"
	rec := assistantwire.UIPlacementRecommendation{
		Baseline: uiplacementsadapt.ComposerBaseline(public.Baseline), IndentChoices: navigationIndentChoices(),
		// The preset catalog is owner-level content and survives the negotiated presentation projection; the final
		// withDigest below covers it.
		Presets: public.Presets,
	}
	menu := []assistantwire.UIPlacementVisibility{pinned, more, hidden}
	toggle := []assistantwire.UIPlacementVisibility{pinned, hidden}
	add := func(defaults *assistantwire.UIPlacementBucket, id assistantwire.UIPlacementID, slot assistantwire.UIPlacementSlotID,
		visibilities []assistantwire.UIPlacementVisibility, variants ...assistantwire.UIPlacementEntryVariantID) {
		defaults.Entries = append(defaults.Entries, assistantwire.UIPlacementEntry{ID: id, Slot: slot, Variant: variants[0]})
		choice := assistantwire.UIPlacementEntryChoices{Scope: defaults.Scope, RegionID: defaults.RegionID, ID: id, Variants: variants, Visibilities: visibilities}
		if slot != "" {
			choice.Slots = []assistantwire.UIPlacementSlotID{"in-composer", "bottom-bar"}
		}
		rec.EntryChoices = append(rec.EntryChoices, choice)
	}
	for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
		composer := assistantwire.UIPlacementBucket{Scope: scope, RegionID: composerRegion}
		add(&composer, "core/composer.context-meter", "bottom-bar", menu, "bar", "ring", "percent")
		add(&composer, "core/composer.model", "in-composer", menu, "full", "compact")
		add(&composer, "core/composer.status-quota", "bottom-bar", menu, "summary", "percent")
		add(&composer, "core/composer.status-workspace", "bottom-bar", menu, "workspace-branch", "branch", "compact")
		add(&composer, "core/composer.status-source", "bottom-bar", menu, "label", "icon")
		add(&composer, "core/composer.permission-mode", "in-composer", menu, "label", "compact")

		footer := assistantwire.UIPlacementBucket{Scope: scope, RegionID: messageFooter}
		add(&footer, "core/message.turn-usage", "", menu, "summary", "compact")
		header := slices.IndexFunc(rec.Baseline, func(bucket assistantwire.UIPlacementBucket) bool {
			return bucket.Scope == scope && bucket.RegionID == ConversationHeader
		})
		if header < 0 {
			header = len(rec.Baseline)
			rec.Baseline = append(rec.Baseline, assistantwire.UIPlacementBucket{Scope: scope, RegionID: ConversationHeader})
		}
		for _, id := range []assistantwire.UIPlacementID{ConversationTasks, conversationLocate, conversationOverview, conversationFiles, conversationNewChat, conversationTerminal} {
			add(&rec.Baseline[header], id, "", menu, "icon", "icon-label")
		}
		sidebarHeader := assistantwire.UIPlacementBucket{Scope: scope, RegionID: "core/navigation.sidebar-header"}
		add(&sidebarHeader, "core/navigation.search-chats", "", toggle, "icon", "icon-label")
		add(&sidebarHeader, "core/navigation.open-split", "", toggle, "icon", "icon-label")
		add(&sidebarHeader, "core/navigation.theme", "", menu, "icon", "icon-label")
		add(&sidebarHeader, "core/navigation.fullscreen", "", menu, "icon", "icon-label")
		sidebarFooter := assistantwire.UIPlacementBucket{Scope: scope, RegionID: "core/navigation.sidebar-footer"}
		add(&sidebarFooter, "core/navigation.sidebar-spaces", "", toggle, "icon-label", "icon", "icon-badge")
		add(&sidebarFooter, "core/navigation.sidebar-usage", "", toggle, "summary", "compact", "icon")
		rec.Baseline = append(rec.Baseline, composer, footer, sidebarHeader, sidebarFooter)
	}
	for _, scope := range []assistantwire.UIPlacementScope{
		"android:compact", "android:regular", "harmony:compact", "harmony:regular", "ios:compact", "ios:regular",
	} {
		rec.EntryChoices = append(rec.EntryChoices, assistantwire.UIPlacementEntryChoices{
			Scope: scope, RegionID: composerRegion, ID: "core/composer.model",
			Variants:     []assistantwire.UIPlacementEntryVariantID{"full", "compact"},
			Visibilities: menu,
		})
	}
	// The background-activity fold is one global two-state switch (#36137): hidden folds, pinned expands. The global
	// choice layers onto every host/form-factor scope and is validated on the negotiated PATCH path.
	rec.EntryChoices = append(rec.EntryChoices, backgroundActivityChoice())
	return withDigest(rec)
}

func scopedHeaderDefaults() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: ConversationTasks, Visibility: more},
				{ID: conversationLocate, Visibility: more},
				{ID: conversationOverview, Visibility: more},
				{ID: conversationFiles, Visibility: more},
				{ID: conversationNewChat, Visibility: more},
			},
		},
		{
			Scope: "web:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{web("core/conversation.chat-width", hidden)},
		},
	}
}

func nativeChatDefaults() []assistantwire.UIPlacementBucket {
	// HarmonyOS and iOS offer these shortcuts in their long-press menus.
	messageMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: messageCopy, Visibility: more},
		{ID: messageFork, Visibility: more},
		{ID: messageQuote, Visibility: more},
		{ID: messageEdit, Visibility: more},
	}
	// Newly supported on Android: opt-in through Interface Layout (#28869).
	androidMessageDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/message.translate", Visibility: hidden},
	}
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "android:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationNewChat, Visibility: pinned},
				{ID: conversationTopics, Visibility: pinned},
			},
		},
		{
			Scope: "android:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationOverview, Visibility: more},
				{ID: conversationFiles, Visibility: more},
				{ID: conversationTopics, Visibility: pinned},
			},
		},
		{
			Scope: "harmony:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(conversationFiles, more, "harmony"),
				{ID: conversationNewChat, Visibility: pinned},
				hostedPlacement(conversationTerminal, more, "harmony"),
			},
		},
		{
			Scope: "ios:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationOverview, Visibility: pinned},
				hostedPlacement(conversationNewChat, pinned, "ios"),
			},
		},
		{
			Scope: "ios:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationFiles, Visibility: more},
			},
		},
		{
			Scope: "macos:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{{ID: conversationTerminal, Visibility: pinned}},
		},
		{Scope: "android:compact", RegionID: messageFooter, Entries: androidMessageDefaults},
		{Scope: "android:regular", RegionID: messageFooter, Entries: androidMessageDefaults},
		{Scope: "harmony:compact", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "harmony:regular", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "ios:compact", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "ios:regular", RegionID: messageFooter, Entries: messageMenuDefaults},
	}
}
