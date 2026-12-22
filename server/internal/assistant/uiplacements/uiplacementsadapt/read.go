package uiplacementsadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Read prepares the canonical layout and its effective buckets from one committed setting.
func Read(current Record, recommendation assistantwire.UIPlacementRecommendation) (assistantwire.UIPlacementState, error) {
	row, layout, err := decodeRow(current)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	state := assistantwire.UIPlacementState{
		Layout: row.Value().receipt(current.EntryPresentation), Recommendation: recommendation, Effective: []assistantwire.UIPlacementBucket{},
		ProtectedUndo: ProtectedUndoProjection(row.Value()),
	}
	projectTimelineMembership(&state.Layout, current.IncludeTimeline)
	for _, scope := range projectionScopes(state.Layout, recommendation) {
		view, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope(string(scope))))
		if failure == nil {
			state.Effective = append(state.Effective, sheetToWire(view)...)
		}
		// Scopes this domain version cannot project remain in the accepted layout and stored row.
	}
	row.Value().effectiveComposer(state.Effective, current.EntryPresentation)
	return state, nil
}

func (row storedLayout) receipt(unified bool) assistantwire.UIPlacementLayout {
	layout := row.layout(unified)
	if !unified {
		legacyPresentation(layout.Baseline)
		legacyPresentation(layout.Overrides)
	}
	return layout
}

func projectionScopes(layout assistantwire.UIPlacementLayout, recommendation assistantwire.UIPlacementRecommendation) []assistantwire.UIPlacementScope {
	// Shared projections also serve clients that have yet to edit their own scope. Materialize any other scope
	// named by the layout or recommendation and let the domain decide whether it can be projected.
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "regular"}
	seen := make(map[assistantwire.UIPlacementScope]bool, len(scopes))
	for _, scope := range scopes {
		seen[scope] = true
	}
	add := func(scope assistantwire.UIPlacementScope) {
		if !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
	}
	for _, buckets := range [][]assistantwire.UIPlacementBucket{layout.Baseline, layout.Overrides, recommendation.Baseline} {
		for _, bucket := range buckets {
			add(bucket.Scope)
		}
	}
	for _, choice := range recommendation.VariantChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.EntryChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.IndentChoices {
		add(choice.Scope)
	}
	return scopes
}
