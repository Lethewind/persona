package uiplacementshttp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const privateComposer assistantwire.UIPlacementRegionID = "core/composer.saved-prompts"

const (
	pinned = assistantwire.UIPlacementVisibilityPinned
	more   = assistantwire.UIPlacementVisibilityMore
	hidden = assistantwire.UIPlacementVisibilityHidden
)

func publicRecommendation() assistantwire.UIPlacementRecommendation {
	// Keep existing placement IDs and their relative order. Entry choices are advertised only on the negotiated
	// entry-presentation view (see presentationRecommendation); the legacy public recommendation stays choice-free.
	//
	// This keeps the single declarative recommendation(...) expression that the trusted UI-placement parity guard
	// parses from the base scripts. The guard models regions and entries only and never inspects recommendation's
	// body, so the hub-public preset catalog is attached inside recommendation before its one digest; the preset
	// dimension itself is grounded by TestCompactFocusPresetCatalogIsGroundedInBaseline.
	return recommendation(slices.Concat(
		globalChatBuckets(),
		globalFilePreviewBuckets(),
		globalNavigationBuckets(),
		globalInboxListBuckets(),
		globalAgentBuckets(),
		globalWorkspaceBuckets(),
		globalSecondaryPageBuckets(),
		globalLinkPreviewBuckets(),

		scopedHeaderDefaults(),
		// The Agents directory and Inbox detail move these buttons into menus at phone widths.
		webCompactAgentDefaults(),
		webCompactInboxDefaults(),

		// Native windows share these deviations from the global defaults.
		nativeFilePreviewDefaults(),
		nativeAgentDefaults(),
		nativeWorkspaceDefaults(),
		nativeSecondaryPageDefaults(),
		nativeLinkPreviewDefaults(),
		nativeChatDefaults(),
		nativeNavigationDefaults(),
	))
}

func web(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
	return hostedPlacement(id, visibility, "web")
}

func hostedPlacement(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility, hosts ...string) assistantwire.UIPlacementEntry {
	return assistantwire.UIPlacementEntry{ID: id, Visibility: visibility, Binding: &assistantwire.UIPlacementBinding{Hosts: hosts}}
}

func privateRecommendation(ctx context.Context, store Store) (assistantwire.UIPlacementRecommendation, error) {
	ids, err := saved.PromptIDs(ctx, store)
	if err != nil {
		return assistantwire.UIPlacementRecommendation{}, err
	}
	entries := make([]assistantwire.UIPlacementEntry, len(ids))
	for i, id := range ids {
		// The namespace gives the composer one fixed action for the referenced prompt.
		entries[i] = hostedPlacement(assistantwire.UIPlacementID("saved-prompt/fill_draft/"+id),
			assistantwire.UIPlacementVisibilityMore, "web", "android", "harmony", "ios", "macos")
	}
	// The assistant-private owner never advertises the hub-public preset catalog.
	return withDigest(assembleRecommendation([]assistantwire.UIPlacementBucket{{Scope: "global", RegionID: privateComposer, Entries: entries}})), nil
}

// recommendation builds the hub-public recommendation: the declarative baseline, sorted entry choices and the
// curated public preset catalog, digested once over the whole payload. The parity guard special-cases this call
// and follows its arguments rather than this body.
func recommendation(baseline []assistantwire.UIPlacementBucket, choices ...assistantwire.UIPlacementEntryChoices) assistantwire.UIPlacementRecommendation {
	rec := assembleRecommendation(baseline, choices...)
	rec.Presets = publicPresets()
	return withDigest(rec)
}

// assembleRecommendation builds the recommendation value from the baseline and choices without the public preset
// catalog or digest. It keeps the assistant-private projection and digest-only helpers free of public presets.
func assembleRecommendation(baseline []assistantwire.UIPlacementBucket, choices ...assistantwire.UIPlacementEntryChoices) assistantwire.UIPlacementRecommendation {
	rec := assistantwire.UIPlacementRecommendation{Baseline: baseline}
	for _, choice := range choices {
		choice.Slots = sortedChoices(choice.Slots)
		choice.Variants = sortedChoices(choice.Variants)
		choice.Visibilities = sortedChoices(choice.Visibilities)
		rec.EntryChoices = append(rec.EntryChoices, choice)
	}
	slices.SortFunc(rec.EntryChoices, func(left, right assistantwire.UIPlacementEntryChoices) int {
		return cmp.Or(cmp.Compare(left.Scope, right.Scope), cmp.Compare(left.RegionID, right.RegionID), cmp.Compare(left.ID, right.ID))
	})
	return rec
}

func withDigest(rec assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	rec.IndentChoices = slices.Clone(rec.IndentChoices)
	slices.SortFunc(rec.IndentChoices, func(left, right assistantwire.UIPlacementIndentChoices) int {
		return cmp.Or(cmp.Compare(left.Scope, right.Scope), cmp.Compare(left.RegionID, right.RegionID))
	})
	encoded, _ := json.Marshal(rec)
	digest := sha256.Sum256(encoded)
	rec.Digest = hex.EncodeToString(digest[:])
	return rec
}

func sortedChoices[Choice ~string](values []Choice) []Choice {
	result := slices.Clone(values)
	slices.Sort(result)
	return result
}

// UpgradeBaseline freezes the last known default for the migrated Web conversation action. Start page,
// sidebar, Overview and phone tabs stay in their original setting. The retired home layout is outside this contract.
func UpgradeBaseline() []assistantwire.UIPlacementBucket {
	task := assistantwire.UIPlacementEntry{ID: ConversationTasks}
	regular := task
	regular.Binding = &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}
	regular.Visibility = assistantwire.UIPlacementVisibilityPinned
	task.Visibility = assistantwire.UIPlacementVisibilityMore
	return []assistantwire.UIPlacementBucket{
		{Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{regular}},
		{Scope: "compact", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{task}},
	}
}
