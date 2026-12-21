package uiplacementshttp

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CompactFocusPresetID is the first built-in curated layout preset. It is offered only to the fixed hub-public owner;
// the assistant-private recommendation carries no preset catalog.
const CompactFocusPresetID assistantwire.UIPlacementPresetID = "compact_focus"

// compactFocusLimit is the shared pointer constructor for region limit leaves.
func compactFocusLimit(value int) *int { return &value }

// compactFocusPreset is the Compact Focus single-owner preset. Its buckets are the canonical global
// target template: a client applying the preset writes the leaves into its current client scope (the
// follow-up Web slice), while the one global product decision, core/message.background-activity, stays
// global. Every region and entry is registered in the public baseline; the catalog completeness test
// in presets_test.go pins that so a renamed or removed ID fails CI instead of drifting the preset.
func compactFocusPreset() assistantwire.UIPlacementPreset {
	return assistantwire.UIPlacementPreset{
		ID: CompactFocusPresetID,
		Overrides: []assistantwire.UIPlacementBucket{
			{
				Scope: "global", RegionID: ConversationHeader, Limit: compactFocusLimit(2),
				Entries: []assistantwire.UIPlacementEntry{
					{ID: conversationFiles, Visibility: more},
					{ID: conversationNewChat, Visibility: more},
				},
			},
			{
				// Collapse the contextual bars so the conversation itself gets the space. The structural chrome
				// (nav rail, pinned anchor, running status and queue strip) stays untouched and therefore visible.
				Scope: "global", RegionID: "core/conversation.chrome",
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/conversation.relation-bar", Visibility: hidden},
					{ID: "core/conversation.topics-bar", Visibility: hidden},
					{ID: "core/conversation.goal-bar", Visibility: hidden},
				},
			},
			{
				// Fold background activity into the compact row. This is the one leaf that remains global on apply.
				Scope: "global", RegionID: messageProcessBlocks,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: messageBackgroundActivity, Visibility: hidden},
				},
			},
			{
				// A denser conversation list: three rows and no per-row machine/origin/hints or hover card.
				Scope: "global", RegionID: "core/navigation.sidebar-conversations", Limit: compactFocusLimit(3),
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/navigation.conversation-status-counts", Visibility: hidden},
					{ID: "core/navigation.conversation-row-machine", Visibility: hidden},
					{ID: "core/navigation.conversation-row-origin", Visibility: hidden},
					{ID: "core/navigation.conversation-row-secondary-hints", Visibility: hidden},
					{ID: "core/navigation.conversation-hover-card", Visibility: hidden},
				},
			},
			{
				// Keep the Agents directory but drop its counts and pinned-chip clutter.
				Scope: "global", RegionID: "core/navigation.sidebar-agents",
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/navigation.sidebar-agents-counts", Visibility: hidden},
					{ID: "core/navigation.sidebar-agents-pinned-chip", Visibility: hidden},
				},
			},
		},
	}
}

// publicPresets returns the curated catalog mounted on the hub-public recommendation. The slice is a fresh value per
// recommendation so callers cannot mutate the package-level catalog through the returned wire struct.
func publicPresets() []assistantwire.UIPlacementPreset {
	return []assistantwire.UIPlacementPreset{compactFocusPreset()}
}
