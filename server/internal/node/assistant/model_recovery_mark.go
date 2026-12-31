package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// W122ModelSession is what a session's record says of its model, for the marks and the route failures.
type W122ModelSession struct {
	found             bool
	protected         bool
	launcher          string
	modelFromRecovery bool
	recovery          *proto.ModelRecovery
}

// W122NewModelSession is the record of one session. main and followsSetting: whose conversation it is; the main one and
// the leaders' are protected.
func W122NewModelSession(found, main, followsSetting bool, launcher string, modelFromRecovery bool, recovery *proto.ModelRecovery) W122ModelSession {
	return W122ModelSession{found: found, protected: W122ProtectedState(found, main, followsSetting), launcher: launcher,
		modelFromRecovery: modelFromRecovery, recovery: recovery}
}

func (s W122ModelSession) Found() bool                    { return s.found }
func (s W122ModelSession) Launcher() string               { return s.launcher }
func (s W122ModelSession) ModelFromRecovery() bool        { return s.modelFromRecovery }
func (s W122ModelSession) Recovery() *proto.ModelRecovery { return s.recovery }

// MarkRecords is the persisted side of the owner's immutable recovery markers.
type MarkRecords interface {
	ModelSession(id string) W122ModelSession
	ModelSessions() map[string]W122ModelSession
	KeepMark(id string, r *proto.ModelRecovery)
	MarksChanged()
}

// MarkOf is conversation id's mark, after a restart the one its record kept; nil for none.
func (o *Owner) MarkOf(d MarkRecords, id string) *proto.ModelRecovery {
	if r, known := o.mark(id); known {
		return r
	}
	return d.ModelSession(id).recovery
}

// PutMark changes conversation id's mark, nil for none, here and in its record.
func (o *Owner) PutMark(d MarkRecords, id string, r *proto.ModelRecovery) {
	o.setMark(id, r)
	o.RecordMark(d, id)
}

// ClearMark ends conversation id's mark, if it has one.
func (o *Owner) ClearMark(d MarkRecords, id string) {
	if o.MarkOf(d, id) == nil {
		return
	}
	o.PutMark(d, id, nil)
	d.MarksChanged()
}

// MarkSwitch has the apps show where a protected conversation went and why (#7824), with the chain's models and its first
// reason.
func (o *Owner) MarkSwitch(d MarkRecords, id, launcher string, s Switch) {
	if !d.ModelSession(id).protected {
		return
	}
	choice := &proto.ModelRecoveryChoice{Effort: s.from.Effort, UseEffort: s.from.UseEffort, Fingerprint: s.from.Fingerprint, Launcher: launcher}
	o.PutMark(d, id, assistantrecovery.BuildSwitch(o.MarkOf(d, id), s.from.Model, s.probeFrom, s.to, assistantrecovery.Reason(s.words),
		s.resets, s.tried, choice, launcher, time.Now().UTC()))
	d.MarksChanged()
}

// MarkExhausted has the apps show that every model a protected conversation's chain could try failed.
func (o *Owner) MarkExhausted(d MarkRecords, id, reason string, resets *time.Time, tried []string) {
	if !d.ModelSession(id).protected {
		return
	}
	o.PutMark(d, id, assistantrecovery.BuildExhausted(o.MarkOf(d, id), reason, resets, tried, time.Now().UTC()))
	d.MarksChanged()
}

// ReleaseMark ends conversation id's hold, what is known against its configured model, and its mark, and says whether it
// had one: RecordMark follows outside the process and recovery locks.
func (o *Owner) ReleaseMark(d MarkRecords, id, configured string) bool {
	st := d.ModelSession(id)
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.releaseMarkLocked(st, id, configured)
}

func (o *Owner) releaseMarkLocked(st W122ModelSession, id, configured string) bool {
	marker := o.markerLocked(id, st.recovery)
	launcher := st.launcher
	if marker != nil && marker.Choice != nil && marker.Choice.Launcher != "" {
		launcher = marker.Choice.Launcher
	}
	o.servedAgainLocked(id, launcher, configured, marker)
	if marker == nil {
		return false
	}
	o.setMarkLocked(id, nil)
	return true
}

// ReturnFor puts a protected conversation's temporary model into its next ordinary message, which asked for askedModel and
// runs on e. release: the configured model is back, and ReleaseMark is to follow for it.
func (o *Owner) ReturnFor(ctx context.Context, d MarkRecords, id, askedModel string, e *modelswitch.Execution, holdExpired bool, probe ModelProbe) (release bool) {
	if e.NewModelChoice {
		// An explicit choice wins even when it names marker.To. Its old marker and hold are committed only after delivery.
		return false
	}
	marker := o.MarkOf(d, id)
	if !assistantrecovery.Switched(marker) || !d.ModelSession(id).protected {
		return false
	}
	if askedModel != marker.From && askedModel != marker.To {
		// Compatibility for callers that do not carry full-choice provenance. End the old marker without rewriting the request.
		o.ClearMark(d, id)
		return false
	}
	now := time.Now()
	natural := assistantrecovery.NaturalExpiry(askedModel, e.Model, marker.From, holdExpired, marker.At, now, assistantrecovery.RefusalSticky)
	confirmed := assistantrecovery.ConfirmedReturn(marker.Returning, marker.ResetsAt, now)
	probeAvailable := false
	if !confirmed && !natural {
		probeAvailable = o.ReturnDue(ctx, d, id, now, probe)
	}
	// The two-hour sticky record must still skip a wasted same-model retry. A confirmed recovery/reset releases all
	// recovery bookkeeping; the pure branch order lives in assistantrecovery.DecideReturn.
	dec := assistantrecovery.DecideReturn(askedModel, e.Model, marker.From, marker.To, holdExpired, probeAvailable,
		marker.At, now, assistantrecovery.RefusalSticky, marker.Returning, marker.ResetsAt)
	switch {
	case dec.Restore():
		// Confirmed recovery is stronger than simultaneous natural expiry: release the hold and unavailable record too.
		e.Model = marker.From
		return true
	case dec.Expire():
		e.Model = marker.From
		o.ClearMark(d, id)
	case dec.ColdSwitch():
		// A cold restart has no hold, but the persisted fallback still applies.
		e.Model = marker.To
		e.PersistedModel = false
		e.FromRecovery = true
	}
	return false
}

// ReturnDue: conversation id's next message is to run on the configured model again.
func (o *Owner) ReturnDue(ctx context.Context, d MarkRecords, id string, at time.Time, probe ModelProbe) bool {
	r := o.MarkOf(d, id)
	if !assistantrecovery.Switched(r) || r.ResetsAt != nil && at.After(*r.ResetsAt) || r.Returning {
		return true
	}
	// The concrete configured model is asked, never the record's: a recovery's send overwrites that with the fallback.
	launcher, probeFrom := d.ModelSession(id).launcher, assistantrecovery.ProbeFrom(r)
	return launcher != "" && probeFrom != "" && probe(ctx, launcher, probeFrom)
}

// ShowMark puts the mark on the session's row. The runtime's own ModelFallback always wins.
func (o *Owner) ShowMark(d MarkRecords, s *proto.Session) {
	if s == nil || s.ModelFallback != nil {
		return
	}
	if f := assistantrecovery.DecorateMarker(o.MarkOf(d, s.SessionID)); f != nil {
		s.ModelFallback = f
	}
}

// W122ResolvedModel returns the concrete gateway identity of an alias for the
// launcher, or the model itself when the catalog does not resolve it.
func W122ResolvedModel(list proto.LauncherModels, model string) string {
	if r := assistantrecovery.ResolvedDefault(list, model); r != "" {
		return r
	}
	for _, m := range list.Models {
		if m.ID == model && m.Resolved != "" {
			return m.Resolved
		}
	}
	return model
}

// SessionMarker decorates a single already-read row with the live recovery state.
func (o *Owner) SessionMarker(id string, row record.View) *proto.ModelRecovery {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.markerLocked(id, row.ModelRecovery())
}

func (o *Owner) markerLocked(id string, saved *proto.ModelRecovery) *proto.ModelRecovery {
	if r, known := o.marks[id]; known {
		return r
	}
	return saved
}
