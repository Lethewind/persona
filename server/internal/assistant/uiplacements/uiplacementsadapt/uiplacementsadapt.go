package uiplacementsadapt

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Record contains either a candidate setting and receipt, or a rejection. The caller publishes the receipt
// only after committing the candidate setting. Scopes optionally overrides the caller's operation-derived invalidation
// scopes (the protected undo restores scopes stored with the consumed marker).
type Record struct {
	EntryPresentation bool
	Stored            json.RawMessage
	Receipt           *assistantwire.UIPlacementReceipt
	Rejection         *assistantwire.UIPlacementRejection
	Scopes            []assistantwire.UIPlacementScope
}

// Initialize takes the initial baseline supplied by the owner when the row is absent. Call from the owner's
// locked first-write transaction so a second initializer observes the accepted row.
func Initialize(current Record, owner assistantwire.UIPlacementOwnerRef, revision assistantwire.UIPlacementRevision, baseline []assistantwire.UIPlacementBucket) (Record, error) {
	if len(current.Stored) != 0 {
		return Record{Stored: current.Stored}, nil
	}
	layout := assistantwire.UIPlacementLayout{Owner: owner, Revision: revision, Baseline: baseline, Overrides: []assistantwire.UIPlacementBucket{}}
	if layout.Baseline == nil {
		layout.Baseline = []assistantwire.UIPlacementBucket{}
	}
	if _, err := restore(layout); err != nil {
		return Record{}, err
	}
	stored, err := json.Marshal(storedLayout{}.merge(layout))
	return Record{Stored: stored}, err
}

// Patch evaluates a batch on the row read inside a transaction, returning a replacement only on success.
// Unknown members in the row stay attached to their original region and entry IDs.
func Patch(current Record, recommendation assistantwire.UIPlacementRecommendation, request assistantwire.UIPlacementPatch, next assistantwire.UIPlacementRevision) (Record, error) {
	row, layout, err := decodeRow(current)
	if err != nil {
		return Record{}, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return Record{}, err
	}
	fresh, failure := outcome.Unpack(uiplacements.ParseRevision(next.String()))
	if failure != nil {
		return Record{}, failureError("next revision", failure)
	}
	// A preset tag names a curated catalog this batch applies. It only labels the single-slot undo marker; the leaf
	// writes still run through Decide unchanged. Validate it fail-closed before any write candidate is built.
	if request.PresetID != "" {
		// Keep owner_mismatch precedence consistent with the HTTP boundary and the protected-undo path.
		if request.Owner != row.Value().Owner.Value() {
			return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}}, nil
		}
		if _, mixed := singletonUndo(request); mixed {
			// A preset marker and the target-less singleton undo are two different restore intents; never mix them.
			return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
		}
		if request.Owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || !recommendationHasPreset(recommendation, request.PresetID) {
			return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
		}
	}
	// A protected single-step undo restores a prior row image; it is not a domain layout command.
	if op, ok := singletonUndo(request); ok {
		return patchProtectedUndo(current, row, request, op, next)
	}
	d := decoder{}
	batch := d.batch(request)
	if d.err != nil {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}
	if current.EntryPresentation {
		layout, err = row.Value().prepareMoves(layout, rec, request.Operations)
		if err != nil {
			return Record{}, err
		}
	}
	// Snapshot the semantic sheets Decide starts from so marker creation only happens on a real layout change.
	before := layoutWire{value: assistantwire.UIPlacementLayout{Owner: row.Value().Owner.Value()}}
	layout.Accept(&before)
	result, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, fresh))
	if failure != nil {
		return Record{Rejection: rejection(failure)}, nil
	}
	wire := layoutWire{value: assistantwire.UIPlacementLayout{Owner: row.Value().Owner.Value()}}
	result.Accept(&wire)
	var stored storedLayout
	if current.EntryPresentation {
		stored = row.Value().mergeComposer(wire.value)
	} else {
		stored = row.Value().merge(wire.value)
	}
	if err := maintainProtectedUndo(&stored, current.Stored, request.Operations, request.PresetID, before.value, wire.value, next); err != nil {
		return Record{}, err
	}
	encoded, err := json.Marshal(row.With(stored))
	if err != nil {
		return Record{}, err
	}
	receipt := &assistantwire.UIPlacementReceipt{Layout: stored.receipt(current.EntryPresentation)}
	receipt.ProtectedUndo = ProtectedUndoProjection(stored)
	return Record{EntryPresentation: current.EntryPresentation, Stored: encoded, Receipt: receipt}, nil
}

// singletonUndo recognizes a batch containing exactly one protected-undo operation.
func singletonUndo(request assistantwire.UIPlacementPatch) (assistantwire.UIPlacementOp, bool) {
	if len(request.Operations) != 1 {
		return assistantwire.UIPlacementOp{}, false
	}
	op := request.Operations[0]
	if op.Op != assistantwire.UIPlacementOpUndoGroupedAdoption {
		return assistantwire.UIPlacementOp{}, false
	}
	return op, true
}

// maintainProtectedUndo keeps at most the latest grouped-adoption or preset record. An explicit adoption or preset tag
// that actually changes the layout binds the prior row image to the committed revision; every other successful write
// advances the revision and invalidates the prior record, which is cleared to avoid residue. The captured image has its
// own top-level protected-undo marker removed so repeated adoptions/presets cannot nest older snapshots inside the new
// one. A no-op write (sheets unchanged) leaves no undo record.
func maintainProtectedUndo(stored *storedLayout, previous json.RawMessage, operations []assistantwire.UIPlacementOp, presetID assistantwire.UIPlacementPresetID, before, after assistantwire.UIPlacementLayout, next assistantwire.UIPlacementRevision) error {
	if (hasGroupedAdoption(operations) || presetID != "") && !sameLayoutSheets(before, after) {
		image, err := stripProtectedUndo(previous)
		if err != nil {
			return err
		}
		stored.ProtectedUndo = &storedProtectedUndo{
			CommittedRevision: next,
			PresetID:          presetID,
			Scopes:            OperationScopes(operations),
			Previous:          image,
		}
		return nil
	}
	stored.ProtectedUndo = nil
	return nil
}

// recommendationHasPreset reports whether the recommendation advertises the named preset catalog.
func recommendationHasPreset(recommendation assistantwire.UIPlacementRecommendation, id assistantwire.UIPlacementPresetID) bool {
	for _, preset := range recommendation.Presets {
		if preset.ID == id {
			return true
		}
	}
	return false
}

// sameLayoutSheets reports whether two encoded layouts differ only in revision. Owner is fixed by the caller.
func sameLayoutSheets(before, after assistantwire.UIPlacementLayout) bool {
	return reflect.DeepEqual(before.Baseline, after.Baseline) && reflect.DeepEqual(before.Overrides, after.Overrides)
}

// Project returns the effective view for the requested scope using the current recommendation.
func Project(current Record, recommendation assistantwire.UIPlacementRecommendation, scope assistantwire.UIPlacementScope) ([]assistantwire.UIPlacementBucket, error) {
	row, layout, err := decodeRow(current)
	if err != nil {
		return nil, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return nil, err
	}
	view, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope(scope.String())))
	if failure != nil {
		return nil, failureError("projection", failure)
	}
	buckets := sheetToWire(view)
	row.Value().effectiveComposer(buckets, current.EntryPresentation)
	return buckets, nil
}

func decodeRow(current Record) (settingshape.Preserving[storedLayout], uiplacements.Layout, error) {
	var row settingshape.Preserving[storedLayout]
	var layout uiplacements.Layout
	if err := json.Unmarshal(current.Stored, &row); err != nil {
		return row, layout, err
	}
	layout, err := restore(row.Value().layout(current.EntryPresentation))
	return row, layout, err
}

func failureError(where string, failure uiplacements.Fail) error {
	return fmt.Errorf("UI placements %s: %s", where, rejection(failure).Code)
}

func rejection(failure uiplacements.Fail) *assistantwire.UIPlacementRejection {
	answer := rejectVisitor{}
	failure.Accept(&answer)
	return &answer.value
}

type rejectVisitor struct {
	value assistantwire.UIPlacementRejection
}

func (v *rejectVisitor) VisitInvalid(code fail.Code, _ fail.Part) { v.set(code, false) }
func (v *rejectVisitor) VisitRefused(code fail.Code)              { v.set(code, false) }
func (v *rejectVisitor) VisitMissing(code fail.Code)              { v.set(code, false) }
func (v *rejectVisitor) VisitConflict(code fail.Code)             { v.set(code, true) }

func (v *rejectVisitor) set(code fail.Code, reread bool) {
	v.value = assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCode(code.Wire()), Reread: reread}
}
