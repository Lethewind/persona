package uiplacementshttp

import "github.com/nwverse/persona/server/internal/assistantwire"

const (
	mobileTabBar  assistantwire.UIPlacementRegionID = "core/navigation.mobile-tab-bar"
	phoneMessages assistantwire.UIPlacementID       = "core/navigation.phone-messages"
)

func navigationIndentChoices() []assistantwire.UIPlacementIndentChoices {
	var choices []assistantwire.UIPlacementIndentChoices
	for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
		choices = append(choices, assistantwire.UIPlacementIndentChoices{
			Scope: scope, RegionID: "core/navigation.sidebar-conversations",
			MinHeadingUnits: 0, MaxHeadingUnits: 4, DefaultHeadingUnits: 3,
			MinRowUnits: 0, MaxRowUnits: 8, DefaultRowUnits: 6,
			Anchors:       []assistantwire.UIPlacementIndentAnchor{assistantwire.UIPlacementIndentAnchorDisclosure, assistantwire.UIPlacementIndentAnchorDot},
			DefaultAnchor: assistantwire.UIPlacementIndentAnchorDisclosure,
		})
	}
	return choices
}

func globalNavigationBuckets() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: "core/navigation.sidebar-header",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.search-chats", pinned),
				web("core/navigation.open-split", pinned),
				web("core/navigation.theme", pinned),
				web("core/navigation.fullscreen", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-conversations", Limit: new(5),
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.conversation-display", pinned),
				web("core/navigation.conversation-create", pinned),
				web("core/navigation.conversation-status-counts", pinned),
				web("core/navigation.conversation-hover-card", pinned),
				web("core/navigation.conversation-view-all", pinned),
				web("core/navigation.conversation-pinned-section", pinned),
				web("core/navigation.conversation-tag-groups", pinned),
				web("core/navigation.conversation-waiting-section", pinned),
				web("core/navigation.conversation-recent-section", pinned),
				web("core/navigation.conversation-direction-todos", pinned),
				web("core/navigation.conversation-direction-details", pinned),
				web("core/navigation.conversation-row-todo-tag", pinned),
				web("core/navigation.conversation-row-machine", pinned),
				web("core/navigation.conversation-row-origin", pinned),
				web("core/navigation.conversation-row-timestamp", pinned),
				web("core/navigation.conversation-row-secondary-hints", pinned),
				hostedPlacement("core/navigation.conversation-row-direction-badge", hidden, "web", "android", "harmony", "ios", "macos"),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-hover-card",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.hover-preview", pinned),
				web("core/navigation.hover-chips", pinned),
				web("core/navigation.hover-activity", pinned),
				web("core/navigation.hover-machine", pinned),
				web("core/navigation.hover-workspace", pinned),
				web("core/navigation.hover-branch", pinned),
				web("core/navigation.hover-source", pinned),
				web("core/navigation.hover-todo", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-conversation-menu",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.conversation-group", more),
				web("core/navigation.conversation-mark-read", more),
				web("core/navigation.conversation-compact", more),
				web("core/navigation.conversation-clear", more),
				web("core/navigation.conversation-new-main", more),
				web("core/navigation.conversation-move-direction", more),
				web("core/navigation.conversation-rename", more),
				web("core/navigation.conversation-archive", more),
				web("core/navigation.conversation-copy-id", more),
				web("core/navigation.conversation-delete", more),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-agents",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.sidebar-agents-section", pinned),
				web("core/navigation.sidebar-agents-counts", pinned),
				web("core/navigation.sidebar-agents-pinned-chip", pinned),
				web("core/navigation.sidebar-agents-display", pinned),
				web("core/navigation.sidebar-agents-add", pinned),
				web("core/navigation.sidebar-history", pinned),
				web("core/navigation.sidebar-terminal", pinned),
				web("core/navigation.sidebar-agents-archives", hidden),
				web("core/navigation.sidebar-agents-mark-all-seen", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-footer",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.sidebar-spaces", pinned),
				web("core/navigation.sidebar-usage", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/usage.popover",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/usage.refresh", pinned),
				web("core/usage.view-toggle", pinned),
				web("core/usage.scale-toggle", pinned),
				web("core/usage.pinned-bar", pinned),
				web("core/usage.reset-timeline", pinned),
				web("core/usage.unconnected", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/usage.task-outcomes",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/usage.task-outcomes.filter-all", hidden),
				web("core/usage.task-outcomes.filter-upgraded", hidden),
				web("core/usage.task-outcomes.filter-unknown", hidden),
				web("core/usage.task-outcomes.filter-open", hidden),
				web("core/usage.task-outcomes.nature-filter", hidden),
				web("core/usage.task-outcomes.type-filter", hidden),
				web("core/usage.task-outcomes.open-detail", hidden),
			},
		},
		{
			// The Web right-hand workspace's New tab (#35847, Settings › Labs › Right-hand workspace): + after its tabs and
			// the page of what the conversation can open there. Shown wherever the trial is on, which is off by default.
			Scope: "global", RegionID: "core/shell.side-workspace",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/shell.side-workspace-new-tab", pinned),
			},
		},
		{
			Scope: "global", RegionID: mobileTabBar, Limit: new(4),
			Entries: []assistantwire.UIPlacementEntry{
				web(phoneMessages, hidden),
				web("core/navigation.phone-external-chats", pinned),
			},
		},
	}
}

func nativeNavigationDefaults() []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{
			Scope: "ios:compact", RegionID: mobileTabBar,
			Entries: []assistantwire.UIPlacementEntry{hostedPlacement(phoneMessages, hidden, "ios")},
		},
	}
}
