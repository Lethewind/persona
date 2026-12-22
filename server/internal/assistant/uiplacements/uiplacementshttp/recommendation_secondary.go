package uiplacementshttp

import "github.com/nwverse/persona/server/internal/assistantwire"

func globalInboxListBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/inbox.list-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/inbox.filters", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.search", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.folders", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/inbox.source-scopes", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.history", pinned, "web", "harmony", "ios", "macos"),
				hostedPlacement("core/inbox.history-refresh", pinned, "web", "harmony"),
				hostedPlacement("core/inbox.selection-actions", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.collaboration-groups", hidden, "android"),
			},
		},
	}
}

func globalSecondaryPageBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/inbox.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/inbox.link-task", pinned),
				hostedPlacement("core/inbox.create-todo", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/inbox.open-source", more, "web", "ios"),
				hostedPlacement("core/inbox.hand-off", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.detail-status", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.reply-quote", pinned, "web", "android", "harmony", "ios"),
				web("core/inbox.handoff-images", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/overview.header",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/overview.follow-all", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/tasks.board-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/tasks.board-find", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/tasks.open-detail", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/tasks.open-workspace", hidden, "android"),
			},
		},
		{
			Scope: "global", RegionID: "core/tasks.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/tasks.split", hidden),
				web("core/tasks.merge", hidden),
				web("core/tasks.parent", hidden),
				web("core/tasks.subtask", hidden),
				web("core/tasks.trace", hidden),
				web("core/tasks.add-gate", hidden),
				web("core/tasks.add-decision", hidden),
				web("core/tasks.external-run", hidden),
				hostedPlacement("core/tasks.done-check", more, "web", "android", "harmony"),
				hostedPlacement("core/tasks.quiet", more, "web", "android", "harmony", "ios"),
				web("core/tasks.refresh", more),
				hostedPlacement("core/tasks.delete", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/tasks.open-deliverables", pinned, "web", "harmony"),
				hostedPlacement("core/tasks.handoff", pinned, "web", "harmony", "ios"),
				web("core/tasks.watch-info", pinned),
				web("core/tasks.role-pipeline", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/schedules.automation-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/schedules.new-routine", pinned),
				web("core/schedules.run-routine", more),
				web("core/schedules.skip-next", more),
				web("core/schedules.edit-routine", more),
				web("core/schedules.delete-routine", more),
				web("core/schedules.remove-watch", pinned),
				web("core/schedules.refresh-subscriptions", pinned),
				web("core/schedules.filter-sources", pinned),
				// The Automation settings row owning the task-outcomes switch is a new
				// optional Core entry, hidden until the owner pins it in the layout editor.
				web("core/schedules.usage-task-outcomes", hidden),
			},
		},
		{
			// Attention-first scheduled-task controls (#24004): shown only when
			// assistant.main_background_to_notifications is on and registered hidden by default.
			Scope: "global", RegionID: "core/schedules.attention",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/schedules.attention-open-chat", hidden),
				web("core/schedules.attention-discuss-main", hidden),
				web("core/schedules.attention-mark-handled", hidden),
				web("core/schedules.attention-mark-seen", hidden),
				web("core/schedules.attention-toggle-quiet", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/devices.actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/devices.view-mode", pinned),
				web("core/devices.load-definition", pinned),
				web("core/devices.add-computer", pinned),
				web("core/devices.copy-setup", pinned),
				web("core/devices.share-setup", pinned),
				web("core/devices.connection-details", pinned),
				web("core/devices.paired-devices", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/projects.spaces-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/projects.space-history", pinned),
				web("core/projects.space-new-chat", pinned),
				web("core/projects.space-refresh", pinned),
				web("core/projects.space-pin", more),
				web("core/projects.space-mute", more),
				web("core/projects.space-edit-readme", more),
				web("core/projects.space-archive", more),
				web("core/projects.space-link-todo", pinned),
				web("core/projects.space-unlink-todo", more),
			},
		},
		{
			Scope: "global", RegionID: "core/messages.workspace-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/messages.pin", pinned),
				web("core/messages.refresh", pinned),
				hostedPlacement("core/messages.new-collaboration", pinned, "web", "android"),
				web("core/messages.settings", pinned),
				hostedPlacement("core/messages.collaboration-mentions", pinned, "web", "android"),
				web("core/messages.collaboration-quarantine", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/todos.calendar-options",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/todos.device-events", hidden, "android"),
			},
		},
		{
			Scope: "global", RegionID: "core/published.card-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/published.manage-data", hidden, "android"),
				hostedPlacement("core/published.permanent-delete", hidden, "android"),
			},
		},
		{
			// The Feishu bot's auto-join rules for meetings (Settings › the Feishu bot, under Join online meetings), hidden
			// until the owner turns them on in Settings › Labs.
			Scope: "global", RegionID: "core/settings.meeting-auto-join",
			Entries: []assistantwire.UIPlacementEntry{
				web("module/lark/meeting-auto-join", hidden),
			},
		},
		{
			// The Web Meetings page's Online meetings card, hidden until the owner turns it on in Settings › Labs › Integrations.
			Scope: "global", RegionID: "core/media.online-meetings",
			Entries: []assistantwire.UIPlacementEntry{
				web("module/recording/online-meetings", hidden),
			},
		},
		{
			// Health's starter on the Web (#36574, Settings › Labs › Health conversations and dashboard): its prompts with the
			// report upload, and Retry when the earlier health chats could not be read. Shown wherever the trial is on, which
			// is off by default.
			Scope: "global", RegionID: "core/media.health-starter",
			Entries: []assistantwire.UIPlacementEntry{
				web("module/health/starter-prompts", pinned),
				web("module/health/starter-retry", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.delivery-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/conversation.stop-background-and-send", hidden, "android"),
			},
		},
	}
}

func webCompactInboxDefaults() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "web:compact", RegionID: "core/inbox.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/inbox.link-task", Visibility: more},
				{ID: "core/inbox.create-todo", Visibility: more},
			},
		},
	}
}

func nativeSecondaryPageDefaults() []assistantwire.UIPlacementBucket {
	iosInboxDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/inbox.create-todo", Visibility: more},
		{ID: "core/inbox.open-source", Visibility: pinned},
		{ID: "core/inbox.hand-off", Visibility: pinned},
		{ID: "core/inbox.detail-status", Visibility: more},
		{ID: "core/inbox.reply-quote", Visibility: more},
	}
	inboxHandOffDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/inbox.hand-off", Visibility: pinned},
	}
	// Web keeps its pinned actions. Both Android window sizes start with the group controls hidden.
	androidMessageDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/messages.new-collaboration", Visibility: hidden},
		{ID: "core/messages.collaboration-mentions", Visibility: hidden},
	}
	androidTaskDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/tasks.done-check", Visibility: pinned},
	}
	harmonyTaskDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/tasks.done-check", Visibility: pinned},
		{ID: "core/tasks.quiet", Visibility: pinned},
		{ID: "core/tasks.delete", Visibility: pinned},
	}
	return []assistantwire.UIPlacementBucket{
		{Scope: "ios:compact", RegionID: "core/inbox.detail-toolbar", Entries: iosInboxDetailDefaults},
		{Scope: "ios:regular", RegionID: "core/inbox.detail-toolbar", Entries: iosInboxDetailDefaults},
		{Scope: "android:compact", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "android:regular", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "harmony:compact", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "harmony:regular", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "android:compact", RegionID: "core/messages.workspace-toolbar", Entries: androidMessageDefaults},
		{Scope: "android:regular", RegionID: "core/messages.workspace-toolbar", Entries: androidMessageDefaults},
		{Scope: "android:compact", RegionID: "core/tasks.detail-toolbar", Entries: androidTaskDetailDefaults},
		{Scope: "android:regular", RegionID: "core/tasks.detail-toolbar", Entries: androidTaskDetailDefaults},
		{Scope: "harmony:compact", RegionID: "core/tasks.detail-toolbar", Entries: harmonyTaskDetailDefaults},
		{Scope: "harmony:regular", RegionID: "core/tasks.detail-toolbar", Entries: harmonyTaskDetailDefaults},
	}
}
