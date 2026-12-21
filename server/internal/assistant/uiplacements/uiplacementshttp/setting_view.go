package uiplacementshttp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Project a fully adopted catalog separately. The accepted baseline may predate most controls.
func recommended(state w.UIPlacementState) ([]w.UIPlacementBucket, error) {
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, state.Layout.Owner, state.Layout.Revision, state.Recommendation.Baseline)
	if err != nil {
		return nil, err
	}
	row.EntryPresentation = true
	full, err := uiplacementsadapt.Read(row, state.Recommendation)
	return full.Effective, err
}

func hosted(b w.UIPlacementBucket) []w.UIPlacementEntry {
	host, _, specific := strings.Cut(b.Scope.String(), ":")
	var entries []w.UIPlacementEntry
	for _, e := range b.Entries {
		if e.Binding != nil && len(e.Binding.Hosts) > 0 && (!specific || slices.Contains(e.Binding.Hosts, host)) {
			e.Binding = nil
			entries = append(entries, e)
		}
	}
	return entries
}

func region(b w.UIPlacementBucket) w.UIPlacementTarget {
	return w.UIPlacementTarget{Scope: b.Scope, RegionID: b.RegionID}
}

func indexBuckets(buckets []w.UIPlacementBucket) map[w.UIPlacementTarget]w.UIPlacementBucket {
	index := make(map[w.UIPlacementTarget]w.UIPlacementBucket, len(buckets))
	for _, b := range buckets {
		b.Entries = hosted(b)
		index[region(b)] = b
	}
	return index
}

// Get groups identical projections across devices. Array order is display order.
func (s Setting) Get(ctx context.Context) (string, error) {
	state, _, err := s.read(ctx)
	if err != nil {
		return "", err
	}
	// The canonical fold bool wins on read, matching the HTTP placement resource, so persona_settings shows the
	// same background-activity visibility every client sees after a change from either surface.
	if s.backgroundActivity != nil {
		_ = s.backgroundActivity.Reconcile(ctx, &state)
	}
	defaults, err := recommended(state)
	if err != nil {
		return "", err
	}
	current := indexBuckets(state.Effective)
	type surface struct {
		Locations        []w.UIPlacementScope   `json:"locations"`
		Recommended      [][]any                `json:"recommended"`
		Effective        [][]any                `json:"effective"`
		Limit            *int                   `json:"limit,omitempty"`
		RecommendedLimit *int                   `json:"recommended_limit,omitempty"`
		Indent           *w.UIPlacementIndent   `json:"indent,omitempty"`
		Variant          w.UIPlacementVariantID `json:"variant,omitempty"`
	}
	rows := func(entries []w.UIPlacementEntry) [][]any {
		result := make([][]any, 0, len(entries))
		for _, e := range entries {
			row := []any{e.ID, e.Visibility}
			if e.Slot != "" || e.Variant != "" {
				row = append(row, e.Slot, e.Variant)
			}
			result = append(result, row)
		}
		return result
	}
	indentTargets := make(map[w.UIPlacementTarget]bool, len(state.Recommendation.IndentChoices))
	for _, choice := range state.Recommendation.IndentChoices {
		indentTargets[w.UIPlacementTarget{Scope: choice.Scope, RegionID: choice.RegionID}] = true
	}
	surfaces := map[w.UIPlacementRegionID][]*surface{}
	seen := map[string]*surface{}
	for _, b := range defaults {
		entries := hosted(b)
		if len(entries) == 0 && !indentTargets[region(b)] {
			continue
		}
		active := current[region(b)]
		group := &surface{Recommended: rows(entries), Effective: rows(active.Entries), Limit: active.Limit, RecommendedLimit: b.Limit, Indent: active.Indent, Variant: active.Variant}
		encoded, _ := json.Marshal(group)
		key := b.RegionID.String() + string(encoded)
		if old := seen[key]; old != nil {
			old.Locations = append(old.Locations, b.Scope)
			continue
		}
		group.Locations = []w.UIPlacementScope{b.Scope}
		seen[key] = group
		surfaces[b.RegionID] = append(surfaces[b.RegionID], group)
	}
	out, err := json.Marshal(map[string]any{
		"format":   "Entries in display order: [id, visibility, slot?, variant?]. Use a location as scope and the surface key as region_id. Recommended entries absent from effective are adopted on first edit. Use set_indent with scope, region_id (no id) and indent for regions listed in indent_choices.",
		"surfaces": surfaces, "entry_choices": state.Recommendation.EntryChoices,
		"indent_choices":  state.Recommendation.IndentChoices,
		"default_choices": map[string]any{"visibilities": w.UIPlacementVisibilities},
	})
	return string(out), err
}
