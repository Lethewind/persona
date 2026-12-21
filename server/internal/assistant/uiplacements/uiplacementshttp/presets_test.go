package uiplacementshttp

import (
	"context"
	"regexp"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var presetIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// TestCompactFocusPresetCatalogIsGroundedInBaseline pins the curated preset against the public baseline so a renamed or
// removed region/entry, an illegal visibility or a negative limit fails CI instead of drifting the preset catalog.
func TestCompactFocusPresetCatalogIsGroundedInBaseline(t *testing.T) {
	rec := publicRecommendation()
	if len(rec.Presets) != 1 {
		t.Fatalf("public recommendation must mount exactly one preset, got %d", len(rec.Presets))
	}
	preset := rec.Presets[0]
	if preset.ID != CompactFocusPresetID || preset.ID.String() != "compact_focus" {
		t.Fatalf("preset id = %q, want compact_focus", preset.ID)
	}
	if !presetIDPattern.MatchString(preset.ID.String()) {
		t.Fatalf("preset id %q does not match the UIPlacementPresetID pattern", preset.ID)
	}

	// Index every baseline bucket by scope+region and its registered entry IDs.
	type regionKey struct {
		scope  assistantwire.UIPlacementScope
		region assistantwire.UIPlacementRegionID
	}
	entries := make(map[regionKey]map[assistantwire.UIPlacementID]bool)
	for _, bucket := range rec.Baseline {
		key := regionKey{bucket.Scope, bucket.RegionID}
		if entries[key] == nil {
			entries[key] = map[assistantwire.UIPlacementID]bool{}
		}
		for _, entry := range bucket.Entries {
			entries[key][entry.ID] = true
		}
	}

	seenRegions := map[assistantwire.UIPlacementRegionID]bool{}
	for _, bucket := range preset.Overrides {
		if bucket.Scope != "global" {
			t.Fatalf("preset %s bucket %s must target the global canonical template, got scope %q",
				preset.ID, bucket.RegionID, bucket.Scope)
		}
		key := regionKey{bucket.Scope, bucket.RegionID}
		registered := entries[key]
		if registered == nil {
			t.Fatalf("preset %s references unregistered region %s/%s", preset.ID, bucket.Scope, bucket.RegionID)
		}
		if seenRegions[bucket.RegionID] {
			t.Fatalf("preset %s repeats region %s", preset.ID, bucket.RegionID)
		}
		seenRegions[bucket.RegionID] = true

		if bucket.Limit != nil && *bucket.Limit < 0 {
			t.Fatalf("preset %s region %s has negative limit %d", preset.ID, bucket.RegionID, *bucket.Limit)
		}
		for _, entry := range bucket.Entries {
			if !registered[entry.ID] {
				t.Fatalf("preset %s region %s references unregistered entry %s", preset.ID, bucket.RegionID, entry.ID)
			}
			if !entry.Visibility.Valid() {
				t.Fatalf("preset %s entry %s has illegal visibility %q", preset.ID, entry.ID, entry.Visibility)
			}
			if entry.Visibility == "" {
				t.Fatalf("preset %s entry %s must set an explicit visibility", preset.ID, entry.ID)
			}
		}
	}

	// The blueprint names the exact regions the preset must cover.
	wantRegions := map[assistantwire.UIPlacementRegionID]bool{
		ConversationHeader:                      false,
		"core/conversation.chrome":              false,
		messageProcessBlocks:                    false,
		"core/navigation.sidebar-conversations": false,
		"core/navigation.sidebar-agents":        false,
	}
	for region := range seenRegions {
		if _, ok := wantRegions[region]; ok {
			wantRegions[region] = true
		}
	}
	for region, found := range wantRegions {
		if !found {
			t.Fatalf("compact_focus must cover region %s", region)
		}
	}
}

// TestPrivateRecommendationCarriesNoPresets keeps the assistant-private owner catalog-free: presets are a fixed
// hub-public curated surface only.
func TestPrivateRecommendationCarriesNoPresets(t *testing.T) {
	rec, err := privateRecommendation(context.Background(), &platformtest.MemStore{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Presets) != 0 {
		t.Fatalf("private recommendation must not advertise presets, got %+v", rec.Presets)
	}
}

// TestPresentationRecommendationKeepsPresets ensures the negotiated entry-presentation view preserves the owner catalog
// and its digest still covers it.
func TestPresentationRecommendationKeepsPresets(t *testing.T) {
	public := publicRecommendation()
	presentation := presentationRecommendation(public)
	if len(presentation.Presets) != len(public.Presets) {
		t.Fatalf("presentation presets = %d, want %d", len(presentation.Presets), len(public.Presets))
	}
	if presentation.Presets[0].ID != CompactFocusPresetID {
		t.Fatalf("presentation preset = %+v", presentation.Presets)
	}
	if presentation.Digest == "" || presentation.Digest == public.Digest {
		t.Fatalf("presentation digest must be its own digest covering presets and choices")
	}
}
