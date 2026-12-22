package uiplacementshttp

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// timelineRecommendation adds the negotiated timeline catalog and baseline to a copy of the selected legacy
// recommendation. The digest is then recomputed over the complete payload; old requests never receive this copy.
func timelineRecommendation(base assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	rec := base
	entries := make([]assistantwire.UIPlacementTimelineEntry, 0, len(assistantwire.UIPlacementTimelineClassIDs))
	catalog := make([]assistantwire.UIPlacementTimelineCatalogEntry, 0, len(assistantwire.UIPlacementTimelineClassIDs))
	for _, class := range assistantwire.UIPlacementTimelineClassIDs {
		position := defaultTimelinePosition(class)
		entries = append(entries, assistantwire.UIPlacementTimelineEntry{ClassID: class, Position: position})
		catalog = append(catalog, assistantwire.UIPlacementTimelineCatalogEntry{
			ClassID: class, Hosts: []string{"web"}, DefaultPosition: position,
		})
	}
	rec.Timeline = &assistantwire.UIPlacementTimelineRecommendation{
		Catalog: catalog,
		Baseline: []assistantwire.UIPlacementTimelineBucket{{
			Scope:             "global",
			Entries:           entries,
			InitialDisclosure: assistantwire.UIPlacementTimelineDisclosureCollapsed,
			Grouping:          assistantwire.UIPlacementTimelineGroupingAdjacent,
			Style:             assistantwire.UIPlacementTimelineStyleCompact,
		}},
		Disclosures: assistantwire.UIPlacementTimelineDisclosures,
		Groupings:   assistantwire.UIPlacementTimelineGroupings,
		Styles:      assistantwire.UIPlacementTimelineStyles,
	}
	rec.Digest = ""
	return withDigest(rec)
}

// The seven classes already produced by the legacy background fold start inside the group. Newer cards, receipts,
// briefings and records start as separate timeline entries; an explicit adoption or edit can change every position.
func defaultTimelinePosition(class assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	switch class {
	case assistantwire.UIPlacementTimelineClassIDSupervision,
		assistantwire.UIPlacementTimelineClassIDConversationRelay,
		assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
		assistantwire.UIPlacementTimelineClassIDScheduledTask,
		assistantwire.UIPlacementTimelineClassIDSettledApproval,
		assistantwire.UIPlacementTimelineClassIDExtensionInfo,
		assistantwire.UIPlacementTimelineClassIDTaskDoneNotice:
		return assistantwire.UIPlacementTimelinePositionInside
	default:
		return assistantwire.UIPlacementTimelinePositionOutside
	}
}

func hasTimelineOperations(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			return true
		}
	}
	return false
}

func hasTimelineAdoption(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		if op.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline {
			return true
		}
	}
	return false
}

// timelineAdoptionPending inspects only the stored adoption marker. A missing section is the unadopted zero value;
// malformed JSON reports false so the normal row decode rejects the request before any profile read.
func timelineAdoptionPending(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var row struct {
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return false
	}
	if len(row.Timeline) == 0 || string(row.Timeline) == "null" {
		return true
	}
	var section struct {
		Adopted bool `json:"adopted"`
	}
	if err := json.Unmarshal(row.Timeline, &section); err != nil {
		return false
	}
	return !section.Adopted
}

// readTimelineFold performs the one authoritative legacy read needed by a first adoption. Later adoptions and every
// other timeline edit leave fold nil and therefore never touch the profile store.
func (h handler) readTimelineFold(ctx context.Context, raw json.RawMessage, fold *bool) (*bool, error) {
	if fold != nil || h.backgroundActivity == nil || !timelineAdoptionPending(raw) {
		return fold, nil
	}
	value, err := h.backgroundActivity.Folded(ctx)
	if err != nil {
		return nil, err
	}
	return &value, nil
}
