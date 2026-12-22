package uiplacementsadapt

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

type storedLayout struct {
	Owner     settingshape.Preserving[assistantwire.UIPlacementOwnerRef] `json:"owner"`
	Revision  assistantwire.UIPlacementRevision                          `json:"revision"`
	Baseline  []settingshape.Preserving[storedBucket]                    `json:"baseline"`
	Overrides []settingshape.Preserving[storedBucket]                    `json:"overrides"`
	// Timeline is an optional scene section in the same row and revision. Legacy writes carry the pointer forward
	// unchanged; timeline writes replace it through the preserving merge in timeline.go.
	Timeline *settingshape.Preserving[storedTimelineSection] `json:"timeline,omitempty"`
	// ProtectedUndo is the single latest grouped-adoption restore record. It is written in the same row update as
	// the layout, so the pre-image and the committed revision can never diverge.
	ProtectedUndo *storedProtectedUndo `json:"protected_undo,omitempty"`
}

// storedProtectedUndo binds the pre-grouped-adoption row image to the revision the adoption committed. The image is
// the exact prior row bytes (unknown members included) and is never projected to clients.
type storedProtectedUndo struct {
	CommittedRevision assistantwire.UIPlacementRevision `json:"committed_revision"`
	PresetID          assistantwire.UIPlacementPresetID `json:"preset_id,omitempty"`
	Scopes            []assistantwire.UIPlacementScope  `json:"scopes,omitempty"`
	Previous          json.RawMessage                   `json:"previous"`
	// TimelineOnly marks an adoption that touched no legacy background leaf, so its undo bypasses the profile bridge.
	TimelineOnly bool `json:"timeline_only,omitempty"`
}

type storedBucket struct {
	Scope           assistantwire.UIPlacementScope                            `json:"scope"`
	RegionID        assistantwire.UIPlacementRegionID                         `json:"region_id"`
	Entries         []settingshape.Preserving[storedEntry]                    `json:"entries,omitempty"`
	Order           []assistantwire.UIPlacementID                             `json:"order,omitempty"`
	StatusPositions []int                                                     `json:"composer_status_positions,omitempty"`
	Limit           *int                                                      `json:"limit,omitempty"`
	Variant         assistantwire.UIPlacementVariantID                        `json:"variant,omitempty"`
	Indent          *settingshape.Preserving[assistantwire.UIPlacementIndent] `json:"indent,omitempty"`
}

type storedEntry struct {
	ID         assistantwire.UIPlacementID                                `json:"id"`
	Binding    *settingshape.Preserving[assistantwire.UIPlacementBinding] `json:"binding,omitempty"`
	Visibility assistantwire.UIPlacementVisibility                        `json:"visibility,omitempty"`
	Slot       assistantwire.UIPlacementSlotID                            `json:"slot,omitempty"`
	Variant    assistantwire.UIPlacementEntryVariantID                    `json:"variant,omitempty"`
}

func (r storedLayout) wire() assistantwire.UIPlacementLayout {
	return assistantwire.UIPlacementLayout{
		Owner: r.Owner.Value(), Revision: r.Revision, Baseline: bucketValues(r.Baseline), Overrides: bucketValues(r.Overrides),
		Timeline: timelineSectionWire(r.Timeline),
	}
}

func bucketValues(buckets []settingshape.Preserving[storedBucket]) []assistantwire.UIPlacementBucket {
	result := make([]assistantwire.UIPlacementBucket, 0, len(buckets))
	for _, bucket := range buckets {
		b := bucket.Value()
		w := assistantwire.UIPlacementBucket{Scope: b.Scope, RegionID: b.RegionID, Order: b.Order, Limit: b.Limit, Variant: b.Variant}
		if b.Indent != nil && b.Indent.Value() != (assistantwire.UIPlacementIndent{}) {
			w.Indent = new(b.Indent.Value())
		}
		for _, entry := range b.Entries {
			e := entry.Value()
			value := assistantwire.UIPlacementEntry{ID: e.ID, Visibility: e.Visibility, Slot: e.Slot, Variant: e.Variant}
			if e.Binding != nil {
				binding := e.Binding.Value()
				value.Binding = &binding
			}
			w.Entries = append(w.Entries, value)
		}
		result = append(result, w)
	}
	return result
}

func (r storedLayout) merge(layout assistantwire.UIPlacementLayout) storedLayout {
	r.Owner = r.Owner.With(layout.Owner)
	r.Revision = layout.Revision
	r.Baseline = mergeBuckets(r.Baseline, layout.Baseline)
	r.Overrides = mergeBuckets(r.Overrides, layout.Overrides)
	return r
}

type bucketKey struct {
	scope assistantwire.UIPlacementScope
	id    assistantwire.UIPlacementRegionID
}

// Merge the recognized leaves by key at every array boundary. Each preserved object retains its own unknown
// members. A cleared entry with unknown members stays addressable by ID.
func mergeBuckets(before []settingshape.Preserving[storedBucket], after []assistantwire.UIPlacementBucket) []settingshape.Preserving[storedBucket] {
	old := make(map[bucketKey]settingshape.Preserving[storedBucket], len(before))
	for _, bucket := range before {
		b := bucket.Value()
		old[bucketKey{b.Scope, b.RegionID}] = bucket
	}
	next := make([]settingshape.Preserving[storedBucket], 0, len(after))
	for _, w := range after {
		bucket := old[bucketKey{w.Scope, w.RegionID}]
		value := storedBucket{
			Scope: w.Scope, RegionID: w.RegionID, Order: w.Order, Limit: w.Limit, Variant: w.Variant,
			StatusPositions: bucket.Value().StatusPositions,
			Entries:         mergeEntries(bucket.Value().Entries, w.Entries),
		}
		var indent settingshape.Preserving[assistantwire.UIPlacementIndent]
		if previous := bucket.Value().Indent; previous != nil {
			indent = *previous
		}
		if w.Indent != nil {
			value.Indent = new(indent.With(*w.Indent))
		} else if len(indent.UnknownNames()) != 0 {
			value.Indent = new(indent.With(assistantwire.UIPlacementIndent{}))
		}
		next = append(next, bucket.With(value))
	}
	return next
}

func mergeEntries(before []settingshape.Preserving[storedEntry], after []assistantwire.UIPlacementEntry) []settingshape.Preserving[storedEntry] {
	old := make(map[assistantwire.UIPlacementID]settingshape.Preserving[storedEntry], len(before))
	for _, entry := range before {
		old[entry.Value().ID] = entry
	}
	next := make([]settingshape.Preserving[storedEntry], 0, len(after))
	for _, w := range after {
		entry := old[w.ID]
		delete(old, w.ID)
		value := storedEntry{ID: w.ID, Visibility: w.Visibility, Slot: w.Slot, Variant: w.Variant}
		if w.Binding != nil {
			var binding settingshape.Preserving[assistantwire.UIPlacementBinding]
			if previous := entry.Value().Binding; previous != nil {
				binding = *previous
			}
			binding = binding.With(*w.Binding)
			value.Binding = &binding
		}
		next = append(next, entry.With(value))
	}
	if len(old) != 0 {
		position := 0
		for _, previous := range before {
			id := previous.Value().ID
			if _, cleared := old[id]; cleared {
				if len(previous.UnknownNames()) == 0 {
					continue
				}
				next = slices.Insert(next, position, previous.With(storedEntry{ID: id}))
			}
			position++
		}
	}
	return next
}
