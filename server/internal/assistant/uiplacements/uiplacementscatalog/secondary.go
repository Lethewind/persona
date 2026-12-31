package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

func inboxListRegionDecls() []regionDecl {
	webInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.search", "core/inbox.filters", "core/inbox.folders",
		"core/inbox.source-scopes", "core/inbox.history", "core/inbox.history-refresh",
		"core/inbox.selection-actions",
	}
	androidInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.source-scopes", "core/inbox.filters", "core/inbox.search",
		"core/inbox.selection-actions", "core/inbox.collaboration-groups",
	}
	harmonyInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.history", "core/inbox.filters", "core/inbox.search",
		"core/inbox.source-scopes", "core/inbox.folders", "core/inbox.history-refresh",
		"core/inbox.selection-actions", "core/inbox.sources", "core/inbox.compose",
	}
	iosInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.source-scopes", "core/inbox.filters", "core/inbox.folders",
		"core/inbox.search", "core/inbox.history", "core/inbox.selection-actions",
	}
	return []regionDecl{
		{
			id: "core/inbox.list-toolbar", domain: "secondary", countRule: CountRuleTruncate,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact":     webInboxListOrder,
				"web:regular":     webInboxListOrder,
				"android:compact": androidInboxListOrder,
				"android:regular": androidInboxListOrder,
				"harmony:compact": harmonyInboxListOrder,
				"harmony:regular": harmonyInboxListOrder,
				"ios:compact":     iosInboxListOrder,
				"ios:regular":     iosInboxListOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/inbox.filters", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.search", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.folders", pinned, "web", "harmony", "ios"),
				hostedEntry("core/inbox.source-scopes", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.history", pinned, "web", "harmony", "ios", "macos"),
				hostedEntry("core/inbox.history-refresh", pinned, "web", "harmony"),
				// iPhone phoneToolbar places selection-actions in moreMenu by default (InboxView.swift);
				// iPad ordinaryToolbar keeps it pinned.
				hostedEntry("core/inbox.selection-actions", pinned, "web", "android", "harmony", "ios").
					scopePreAdoption("ios:compact", more),
				hostedEntry("core/inbox.collaboration-groups", hidden, "android"),
				// Harmony phone shell module "more" menu copies of the inbox sources shortcut and
				// compose action. The shell mount is distinct from the in-page inbox toolbar.
				hostedEntry("core/inbox.sources", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/inbox.compose", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
			},
		},
	}
}

func secondaryPageRegionDecls() []regionDecl {
	androidInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.hand-off", "core/inbox.reply-quote",
	}
	harmonyInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.hand-off", "core/inbox.create-todo", "core/inbox.reply-quote",
	}
	iosInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.create-todo", "core/inbox.open-source",
		"core/inbox.hand-off", "core/inbox.reply-quote",
	}
	harmonyTaskDetailOrder := []assistantwire.UIPlacementID{
		"core/tasks.handoff", "core/tasks.done-check", "core/tasks.quiet",
		"core/tasks.open-deliverables", "core/tasks.external-run",
		"core/tasks.add-gate", "core/tasks.mark-seen", "core/tasks.delete",
	}
	iosTaskDetailOrder := []assistantwire.UIPlacementID{
		"core/tasks.quiet", "core/tasks.handoff", "core/tasks.delete",
		"core/tasks.edit", "core/tasks.mark-seen", "core/tasks.add-gate",
		"core/tasks.rename", "core/tasks.link-agent",
	}
	return []regionDecl{
		{
			id: "core/inbox.detail-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidInboxDetailOrder,
				"android:regular": androidInboxDetailOrder,
				"harmony:compact": harmonyInboxDetailOrder,
				"harmony:regular": harmonyInboxDetailOrder,
				"ios:compact":     iosInboxDetailOrder,
				"ios:regular":     iosInboxDetailOrder,
			},
			entries: []entryDecl{
				webEntry("core/inbox.link-task", pinned).recAt("web:compact", more).web("web:regular", more),
				hostedEntry("core/inbox.create-todo", pinned, "web", "harmony", "ios").
					recAt("web:compact", more).
					recAtBoth("ios", more),
				hostedEntry("core/inbox.open-source", more, "web", "ios").
					recAtBoth("ios", pinned),
				hostedEntry("core/inbox.hand-off", more, "web", "android", "harmony", "ios").
					recAtBoth("ios", pinned).
					recAtBoth("android", pinned).
					recAtBoth("harmony", pinned),
				hostedEntry("core/inbox.detail-status", pinned, "web", "android", "harmony", "ios").
					recAtBoth("ios", more),
				hostedEntry("core/inbox.reply-quote", pinned, "web", "android", "harmony", "ios").
					recAtBoth("ios", more),
				webEntry("core/inbox.handoff-images", hidden),
			},
		},
		{
			id: "core/overview.header", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/overview.follow-all", pinned),
			},
		},
		{
			id: "core/tasks.board-toolbar", domain: "secondary", countRule: CountRuleTruncate,
			entries: []entryDecl{
				hostedEntry("core/tasks.board-find", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/tasks.open-detail", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/tasks.open-workspace", hidden, "android"),
				hostedEntry("core/tasks.create", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned).
					recAt("ios:compact", hidden, "ios").
					recAt("ios:regular", hidden, "ios").
					hostPreAdoption("ios", pinned),
				hostedEntry("core/tasks.board-refresh", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
				webEntry("module/task-workspace/board-mode", hidden).webPreAdoptionMount(pinned),
				webEntry("module/task-workspace/panorama", hidden),
			},
		},
		{
			id: "core/tasks.list-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				iosAdopted(hostedEntry("core/tasks.list-complete", hidden, "ios"), more),
				iosAdopted(hostedEntry("core/tasks.list-delete", hidden, "ios"), more),
				iosAdopted(hostedEntry("core/tasks.list-open", hidden, "ios"), more),
			},
		},
		{
			id: "core/tasks.direction-okr", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/task-workspace/direction-okr", pinned),
			},
		},
		{
			id: "core/tasks.detail-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"harmony:compact": harmonyTaskDetailOrder,
				"harmony:regular": harmonyTaskDetailOrder,
				"ios:compact":     iosTaskDetailOrder,
				"ios:regular":     iosTaskDetailOrder,
			},
			entries: []entryDecl{
				webEntry("core/tasks.split", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.merge", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.parent", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.subtask", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.trace", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.add-gate", hidden).webPreAdoptionMount(more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more).
					recAt("ios:compact", hidden, "ios").
					recAt("ios:regular", hidden, "ios").
					hostPreAdoption("ios", more),
				webEntry("core/tasks.add-decision", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.external-run", hidden).webPreAdoptionMount(more).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
				hostedEntry("core/tasks.done-check", more, "web", "android", "harmony").
					recAtBoth("android", pinned).
					recAtBoth("harmony", pinned),
				hostedEntry("core/tasks.quiet", more, "web", "android", "harmony", "ios").
					recAtBoth("harmony", pinned),
				webEntry("core/tasks.refresh", more),
				hostedEntry("core/tasks.mark-seen", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned).
					recAt("ios:compact", hidden, "ios").
					recAt("ios:regular", hidden, "ios").
					hostPreAdoption("ios", more),
				hostedEntry("core/tasks.delete", more, "web", "android", "harmony", "ios").
					recAtBoth("harmony", pinned),
				hostedEntry("core/tasks.open-deliverables", pinned, "web", "harmony"),
				hostedEntry("core/tasks.handoff", pinned, "web", "harmony", "ios"),
				iosAdopted(hostedEntry("core/tasks.edit", hidden, "ios"), more),
				iosAdopted(hostedEntry("core/tasks.rename", hidden, "ios"), more),
				iosAdopted(hostedEntry("core/tasks.link-agent", hidden, "ios"), more),
				webEntry("core/tasks.watch-info", pinned),
				webEntry("core/tasks.role-pipeline", hidden),
				webEntry("core/tasks.story-diagram", hidden),
				webEntry("core/tasks.story-claim-link", hidden),
				webEntry("core/tasks.story-latest-claim", hidden),
				webEntry("core/tasks.story-recorded-claim", hidden),
				webEntry("core/tasks.story-reported-claim", hidden),
				webEntry("core/tasks.story-summary-change", hidden),
				webEntry("core/tasks.story-scene-change", hidden),
				webEntry("core/tasks.story-event-evidence", hidden),
				webEntry("core/tasks.story-history-events", hidden),
				webEntry("core/tasks.story-origin-event", hidden),
				webEntry("core/tasks.story-prior-decisions", hidden),
				webEntry("core/tasks.story-journey-body", hidden),
				webEntry("core/tasks.story-scene-journey", hidden),
				webEntry("core/tasks.story-shared-journey", hidden),
				webEntry("core/tasks.agent-steps", hidden),
			},
		},
		{
			id: "core/schedules.automation-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/schedules.new-routine", pinned),
				webEntry("core/schedules.run-routine", more),
				webEntry("core/schedules.skip-next", more),
				webEntry("core/schedules.edit-routine", more),
				webEntry("core/schedules.delete-routine", more),
				webEntry("core/schedules.remove-watch", pinned),
				webEntry("core/schedules.refresh-subscriptions", pinned),
				webEntry("core/schedules.filter-sources", pinned),
				webEntry("core/schedules.usage-task-outcomes", hidden),
			},
		},
		{
			id: "core/schedules.attention", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/schedules.attention-open-chat", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-discuss-main", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-mark-handled", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-mark-seen", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-toggle-quiet", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/devices.actions", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/devices.view-mode", pinned),
				webEntry("core/devices.load-definition", pinned).webBoth(hidden),
				webEntry("core/devices.add-computer", pinned),
				webEntry("core/devices.copy-setup", pinned),
				webEntry("core/devices.share-setup", pinned),
				webEntry("core/devices.connection-details", pinned),
				webEntry("core/devices.paired-devices", pinned),
				webEntry("core/devices.work-dir", hidden),
				// Harmony machine detail danger-zone initiate-remove button; the dialog's
				// confirm/cancel actions stay exempt (#45619).
				hostedEntry("core/devices.remove-machine", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", pinned),
			},
		},
		{
			id: "core/projects.spaces-actions", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/projects.space-history", pinned),
				webEntry("core/projects.space-new-chat", pinned),
				webEntry("core/projects.space-refresh", pinned).webBoth(more),
				webEntry("core/projects.space-pin", more),
				webEntry("core/projects.space-mute", more),
				hostedEntry("core/projects.space-edit-readme", more, "web", "android").recAtBoth("android", hidden).hostPreAdoption("android", more),
				hostedEntry("core/projects.space-archive", more, "web", "android").recAtBoth("android", hidden).hostPreAdoption("android", more),
				webEntry("core/projects.space-link-todo", pinned),
				webEntry("core/projects.space-unlink-todo", more),
			},
		},
		{
			id: "core/messages.workspace-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/messages.pin", pinned),
				webEntry("core/messages.refresh", pinned).webBoth(more),
				hostedEntry("core/messages.new-collaboration", pinned, "web", "android").recAtBoth("android", hidden),
				webEntry("core/messages.settings", pinned),
				hostedEntry("core/messages.collaboration-mentions", pinned, "web", "android").recAtBoth("android", hidden),
				webEntry("core/messages.collaboration-quarantine", pinned),
				webEntry("core/messages.collaboration-next-round", hidden),
				webEntry("core/messages.collaboration-chair-advice", hidden),
				webEntry("core/messages.collaboration-result-links", hidden),
			},
		},
		{
			id: "core/todos.calendar-options", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/todos.device-events", hidden, "android"),
			},
		},
		{
			id: "core/published.card-actions", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/published.manage-data", hidden, "android"),
				hostedEntry("core/published.permanent-delete", hidden, "android"),
			},
		},
		{
			id: "core/settings.meeting-auto-join", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/lark/meeting-auto-join", hidden),
			},
		},
		{
			id: "core/settings.assistant-migration", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/assistant-migration", hidden, "web", "ios"),
			},
		},
		{
			id: "core/media.online-meetings", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/recording/online-meetings", hidden),
			},
		},
		{
			id: "core/media.health-starter", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/health/starter-prompts", pinned),
				webEntry("module/health/starter-retry", pinned),
			},
		},
		{
			id: "core/conversation.delivery-actions", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/conversation.stop-background-and-send", hidden, "android"),
			},
		},
	}
}

// webFixedRegionDecls lists Web controls that keep their place: a layout only shows or hides them, and each stays where
// it has always been until someone chooses.
func webFixedRegionDecls() []regionDecl {
	return []regionDecl{
		{
			id: "core/composer.attachment-preview-tools", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/composer.attachment-annotate-box", hidden).webPreAdoptionMount(pinned),
				webEntry("core/composer.attachment-annotate-pen", hidden).webPreAdoptionMount(pinned),
				webEntry("core/composer.attachment-crop", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/message.attachment-actions", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/message.attachment-edit", hidden).webPreAdoptionMount(pinned),
				webEntry("core/message.attachment-download", hidden).webPreAdoptionMount(pinned),
				webEntry("core/message.attachment-comment", hidden).webPreAdoptionMount(pinned),
				webEntry("core/message.attachment-open-in-files", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/conversation.side-chat-actions", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.side-chat-new", hidden).webPreAdoptionMount(pinned),
				webEntry("core/conversation.side-chat-history", hidden).webPreAdoptionMount(pinned),
				webEntry("core/conversation.derived-chat-search", hidden).webPreAdoptionMount(pinned),
				webEntry("core/conversation.derived-chat-filter", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/conversation.search-topics-and-pins", domain: "chat", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/conversation.pins-share", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/extensions.published-pages-toolbar", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/extensions.published-refresh", hidden).webPreAdoptionMount(pinned),
				webEntry("core/extensions.published-filter", hidden).webPreAdoptionMount(pinned),
				webEntry("core/extensions.published-sign-out", hidden).webPreAdoptionMount(pinned),
				webEntry("core/extensions.published-delete", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/knowledge.toolbar", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/knowledge.search", hidden).webPreAdoptionMount(pinned),
				webEntry("core/knowledge.filter-kind", hidden).webPreAdoptionMount(pinned),
				// Harmony shell knowledge module "more" menu map shortcut. The in-page
				// KnowledgeListPresentation only forwards openMap; the governed mount is Index.
				hostedEntry("core/knowledge.map", hidden).
					recAt("harmony:compact", hidden, "harmony").
					recAt("harmony:regular", hidden, "harmony").
					hostPreAdoption("harmony", more),
			},
		},
		{
			id: "core/execution.pool-studio-actions", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/execution.pool-usage", hidden).webPreAdoptionMount(pinned),
				webEntry("core/execution.pool-definitions", hidden).webPreAdoptionMount(pinned),
				webEntry("core/execution.topology-zones", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/devices.screen-sharing-toolbar", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/devices.screen-share-mode", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/shell.desktop-and-spatial-chrome", domain: "navigation", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/shell.desktop-search", hidden).webPreAdoptionMount(pinned),
				webEntry("core/shell.split-stage-presets", hidden).webPreAdoptionMount(pinned),
			},
		},
	}
}
