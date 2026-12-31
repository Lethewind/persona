package record

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelFields is the model the session runs with, the picks waiting for its next message and the stretches it continues. Only this file changes a field of it.
type modelFields struct {
	model             string
	modelFingerprint  string
	modelEffort       string
	modelSource       modelhttp.Source
	modelFromRecovery bool
	modelRecovery     *proto.ModelRecovery
	pendingSwitch     *proto.PendingSwitch
	pendingModel      *recordwire.QueuedModel
	engineHistory     []proto.EngineLeg
	pendingHandoff    *recordwire.Handoff
}

// clone returns f with its own copy of everything it points to.
func (f modelFields) clone() modelFields {
	f.modelRecovery = CloneDeep(f.modelRecovery)
	f.pendingSwitch = CloneDeep(f.pendingSwitch)
	f.pendingModel = CloneDeep(f.pendingModel)
	f.engineHistory = CloneSlice(f.engineHistory)
	f.pendingHandoff = CloneDeep(f.pendingHandoff)
	return f
}

func decodeModel(w wireRow) modelFields {
	return modelFields{
		model:             w.Model,
		modelFingerprint:  w.ModelFingerprint,
		modelEffort:       w.ModelEffort,
		modelSource:       w.ModelSource,
		modelFromRecovery: w.ModelFromRecovery,
		modelRecovery:     w.ModelRecovery,
		pendingSwitch:     w.PendingSwitch,
		pendingModel:      w.PendingModel,
		engineHistory:     w.EngineHistory,
		pendingHandoff:    w.PendingHandoff,
	}
}

func (f modelFields) encode(w *wireRow) {
	w.Model = f.model
	w.ModelFingerprint = f.modelFingerprint
	w.ModelEffort = f.modelEffort
	w.ModelSource = f.modelSource
	w.ModelFromRecovery = f.modelFromRecovery
	w.ModelRecovery = f.modelRecovery
	w.PendingSwitch = f.pendingSwitch
	w.PendingModel = f.pendingModel
	w.EngineHistory = f.engineHistory
	w.PendingHandoff = f.pendingHandoff
}

func modelOf(model, effort string) modelFields { return modelFields{model: model, modelEffort: effort} }

func sourcedModel(model, effort string, src modelhttp.Source) modelFields {
	return modelFields{model: model, modelEffort: effort, modelSource: src}
}

func printedModel(model, fingerprint, effort string) modelFields {
	return modelFields{model: model, modelFingerprint: fingerprint, modelEffort: effort}
}

func claudeModel(e recordwire.TerminalExecution, effort string, src modelhttp.Source) modelFields {
	return modelFields{model: e.Model, modelFingerprint: e.Fingerprint, modelEffort: effort, modelSource: src}
}

func switchedModel(model, effort string, legs []proto.EngineLeg) modelFields {
	return modelFields{model: model, modelEffort: effort, engineHistory: slices.Clone(legs)}
}

// run records the model a process was started with.
func (f *modelFields) run(model, fingerprint, effort string) {
	f.model, f.modelFingerprint, f.modelEffort = model, fingerprint, effort
}

func (f *modelFields) runs(model, fingerprint, effort string) bool {
	return f.model == model && f.modelFingerprint == fingerprint && f.modelEffort == effort
}

func (f *modelFields) setSource(src modelhttp.Source, may bool) bool {
	return setIf(&f.modelSource, src, may)
}

func (f *modelFields) fromRecovery(recovered bool) { f.modelFromRecovery = recovered }

// accept records the model an accepted runtime start says it runs; clear drops one that is the launcher's default now.
func (f *modelFields) accept(model, effort string, clear bool) bool {
	changed := setIf(&f.model, model, model != "" || clear)
	return cmp.Or(setIf(&f.modelFingerprint, "", changed), setIf(&f.modelEffort, effort, effort != ""), changed)
}

// acceptPicked is accept for a start that names a model only when it was asked for one.
func (f *modelFields) acceptPicked(model, effort string) bool {
	return cmp.Or(setIf(&f.model, model, model != ""), setIf(&f.modelEffort, effort, effort != ""))
}

func (f *modelFields) confirmEffort(effort string) bool { return setIf(&f.modelEffort, effort, true) }

// resumeFrom keeps, for a resume, what later writers own as the record has it now: a switch to another launcher still
// waits for the next message (switchflow/launcher.go), and a newer pick wins.
func (f *modelFields) resumeFrom(prev modelFields) {
	f.pendingSwitch, f.pendingHandoff, f.engineHistory = prev.pendingSwitch, prev.pendingHandoff, prev.engineHistory
	f.pendingModel = prev.pendingModel
}

// failPick marks the pick the start was made for as failed while it is the one that counts, and returns the mark.
func (f *modelFields) failPick(pick *ResumePick, prev modelFields, id string) *recordwire.QueuedModel {
	if pick == nil {
		return nil
	}
	current := pick.memoryCurrent == nil && prev.pendingModel == pick.pick
	if pick.memoryCurrent != nil {
		// The shared book is asked whatever the record says: it answers under its own lock.
		current = pick.memoryCurrent(id) && prev.pendingModel == nil && prev.pendingSwitch == nil
	}
	if pick.pick == nil || !current {
		return nil
	}
	f.pendingModel = pick.pick.Failed(pick.gone)
	return f.pendingModel
}

func (f *modelFields) switchedFrom(legs []proto.EngineLeg) { f.engineHistory = legs }

// keepDuringRetry keeps a pick made or cancelled since before was read.
func (f *modelFields) keepDuringRetry(cur, before modelFields) {
	if !cur.samePick(before) {
		f.pendingSwitch, f.pendingModel = cur.pendingSwitch, cur.pendingModel
	}
}

func (f *modelFields) samePick(o modelFields) bool {
	return f.pendingSwitch == o.pendingSwitch && f.pendingModel == o.pendingModel
}

// resetUnchanged drops a pick that is still the one before had.
func (f *modelFields) resetUnchanged(before modelFields) {
	if f.samePick(before) {
		f.pendingSwitch, f.pendingModel = nil, nil
	}
}

// withdrawFailure puts back the pick before had for failed, the mark the start being undone wrote. A newer pick is a
// later edit and stays.
func (f *modelFields) withdrawFailure(failed *recordwire.QueuedModel, before modelFields) {
	if failed != nil && f.pendingModel == failed && f.pendingSwitch == before.pendingSwitch {
		f.pendingModel = before.pendingModel
	}
}

// takeSwitch takes what a launcher switch owns of from.
func (f *modelFields) takeSwitch(from modelFields) {
	f.run(from.model, from.modelFingerprint, from.modelEffort)
	f.modelSource, f.pendingSwitch, f.pendingModel = from.modelSource, from.pendingSwitch, from.pendingModel
	f.engineHistory, f.pendingHandoff = from.engineHistory, from.pendingHandoff
}

func (f *modelFields) restore(r *LaunchRestore) {
	f.run(r.model, r.modelFingerprint, r.modelEffort)
	f.pendingSwitch = nil // a failed switch is dropped
}

// startOver is restore for a session that had no record before the switch.
func (f *modelFields) startOver() {
	f.run("", "", "")
	f.pendingSwitch = nil
}

// release clears what goes to the session the conversation moved to.
func (f *modelFields) release() { f.engineHistory, f.pendingSwitch, f.pendingHandoff = nil, nil, nil }

func (f *modelFields) arrive(t recordwire.SwitchTarget) {
	f.engineHistory, f.pendingSwitch = slices.Clone(t.Legs), nil
	f.model, f.modelEffort = cmp.Or(f.model, t.Model), cmp.Or(f.modelEffort, t.Effort)
}

// ResumePick is the model pick a resumed Claude start captured before opening its tab. A stored pick is settled by
// instance identity under the record lock; one from the switch book asks the book again.
type ResumePick struct {
	pick          *recordwire.QueuedModel
	memoryCurrent func(id string) bool // nil for a pick stored on the record
	gone          string
}

// PickClaim names the stored pick a resume read. Only the start it is for consumes it.
type PickClaim struct{ pick *recordwire.QueuedModel }

// Resume is the claim as the start takes it, false when the record held no pick. gone is the reason it fails with.
func (c PickClaim) Resume(gone string) (*ResumePick, bool) {
	return &ResumePick{pick: c.pick, gone: gone}, c.pick != nil
}

// MemoryPick is a pick of the switch book, nil for none. current says, asked while the record is locked, whether the
// book still holds that very pick for the session.
func MemoryPick(pick *recordwire.QueuedModel, current func(id string) bool, gone string) *ResumePick {
	return &ResumePick{pick: pick, memoryCurrent: current, gone: gone}
}

// Settles says the book's slot is the pick's to clear: it holds that instance still, or nothing. A newer pick stays.
func (p *ResumePick) Settles(book *recordwire.QueuedModel) bool {
	return p.pick != nil && (book == nil || book == p.pick)
}

// MadeAt says whether the pick was made at that time, as the book's retry of it notes.
func (p *ResumePick) MadeAt(at time.Time) bool { return p.pick != nil && p.pick.At == at }

// QueueLauncher records a launcher switch pick (nil cancels it) in the same write; the mutex rule is QueueLauncherSwitch.
func (s *Store) QueueLauncher(id string, ps *proto.PendingSwitch) bool {
	return s.update(id, func(v *row) (changed bool) {
		f := &v.model
		f.pendingSwitch, f.pendingModel, changed = QueueLauncherSwitch(f.pendingSwitch, f.pendingModel, ps)
		return changed
	})
}

// QueueModel records a model queue pick (nil cancels it) in the same write; the mutex rule is the package's QueueModel.
func (s *Store) QueueModel(id string, model *recordwire.QueuedModel) bool {
	return s.update(id, func(v *row) (changed bool) {
		f := &v.model
		f.pendingSwitch, f.pendingModel, changed = QueueModel(f.pendingSwitch, f.pendingModel, model)
		return changed
	})
}

// ClaimTerminalModel stores the running terminal's confirmed model and clears its fingerprint.
func (s *Store) ClaimTerminalModel(id, model string) bool {
	return s.update(id, func(v *row) (changed bool) {
		f := &v.model
		f.model, f.modelFingerprint, changed = ClaimTerminalModel(f.model, f.modelFingerprint, model)
		return changed
	})
}

// RetargetStoppedLauncher always persists the stopped-session launcher/model retarget, clearing its fingerprint and pending switch.
func (s *Store) RetargetStoppedLauncher(id, launcher, model string) {
	s.update(id, func(v *row) bool {
		v.launch.setLauncher(launcher, true)
		v.model.model, v.model.modelFingerprint, v.model.pendingSwitch = model, "", nil
		return true
	})
}

// RecordRuntimeModelEffort records a confirmed runtime session.modes model/effort change on the session record.
func (s *Store) RecordRuntimeModelEffort(id string, change recordwire.RuntimeModel) bool {
	return s.update(id, func(v *row) (changed bool) {
		f := &v.model
		f.model, f.modelEffort, f.modelFingerprint, changed = RuntimeModelPatch(f.model, f.modelEffort, f.modelFingerprint, change)
		return changed
	})
}

// RecordSendSource records whose model access a send to an ordinary session uses.
func (s *Store) RecordSendSource(id string, src modelhttp.Source) {
	s.update(id, func(v *row) bool { v.model.modelSource = src.Safe(); return true })
}

// SaveModelRecovery stores the live recovery marker (nil included) on the record once per call, even when the pointer
// is unchanged. It changes only the marker; a missing row writes nothing.
func (s *Store) SaveModelRecovery(id string, marker *proto.ModelRecovery) {
	s.update(id, func(v *row) bool {
		v.model.modelRecovery = CloneDeep(marker)
		return true
	})
}

// ClearStaleModel clears the persisted model only when the current row still names badModel on the same launcher
// (an empty launcher on either side matches). It returns the actual cleared bit, never the row-existence bit.
func (s *Store) ClearStaleModel(id, launcher, badModel string) (cleared bool) {
	if s == nil || id == "" || badModel == "" {
		return false
	}
	s.update(id, func(v *row) bool {
		cleared = ClearStaleModel(v.model.model, launcher, v.launch.launcher, badModel)
		if cleared {
			v.model.run("", StaleModelFingerprint, "")
			v.model.modelFromRecovery = false
		}
		return cleared
	})
	return cleared
}

// HandoffClaim is the private stored-instance identity only PendingHandoff issues.
type HandoffClaim struct{ h *recordwire.Handoff }

// PendingHandoff returns a content copy of id's held handoff with a claim on the stored instance.
func (s *Store) PendingHandoff(id string) (recordwire.Handoff, HandoffClaim, bool) {
	v, ok := s.readRow(id)
	if !ok || v.model.pendingHandoff == nil {
		return recordwire.Handoff{}, HandoffClaim{}, false
	}
	return *v.model.pendingHandoff, HandoffClaim{h: v.model.pendingHandoff}, true
}

// HoldHandoff stores the content as a new instance; a missing record is left unchanged.
func (s *Store) HoldHandoff(id string, h recordwire.Handoff) {
	s.update(id, func(v *row) bool {
		v.model.pendingHandoff = &h
		return true
	})
}

// ConsumeHandoff clears the exact instance the claim names (a late receipt cannot clear a newer same-text handoff);
// a nil claim clears whichever handoff is current. The pointer is the one stored at read time, so a record restored
// from storage keeps the same identity within the loaded state.
func (s *Store) ConsumeHandoff(id string, claim *HandoffClaim) bool {
	return s.update(id, func(v *row) bool {
		f := &v.model
		if f.pendingHandoff == nil || claim != nil && claim.h != nil && f.pendingHandoff != claim.h {
			return false
		}
		f.pendingHandoff = nil
		return true
	})
}

// TransferEngineHistory records the stretches a switch hands to a session starting under it (nil withdraws them
// after a certainly failed start); unchanged stretches are skipped.
func (s *Store) TransferEngineHistory(id string, legs []proto.EngineLeg) {
	s.update(id, func(v *row) bool {
		if proto.SameEngineHistory(v.model.engineHistory, legs) {
			return false
		}
		v.model.engineHistory = slices.Clone(legs)
		return true
	})
}

// withdrawSwitch clears the history and pending switch of a session a failed switch made no record of.
func (f *modelFields) withdrawSwitch() bool {
	if f.engineHistory == nil && f.pendingSwitch == nil {
		return false
	}
	f.engineHistory, f.pendingSwitch = nil, nil
	return true
}

// chooseStopped records the model chosen for a conversation that does not run.
func (f *modelFields) chooseStopped(c recordwire.StoppedChoice) {
	if c.Effort != "" {
		f.modelEffort = c.Effort
	}
	if c.RequestedModel != "" {
		f.model, f.modelFingerprint = c.StoredModel, ""
	}
}
