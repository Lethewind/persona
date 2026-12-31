package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProtectedExecution includes turns whose role is known before their session exists.
func ProtectedExecution(e modelswitch.Execution) bool {
	return e.Supervision || modelswitch.StrictProtectedExecution(e)
}

// ProtectedTurn applies the same rule at admission and to a retry queued before handover.
func (st W122ModelSession) ProtectedTurn(e modelswitch.Execution) bool {
	return ProtectedExecution(e) || st.protected
}

// ResultKinds keeps the gateway's reset wait for ordinary turns. Only a strict
// task owns a bounded local retry of a gateway quota failure.
func (d ModelRecords) ResultKinds(id string, resumes bool, text, kind string) []string {
	gateway := kind == proto.TurnErrorUsageLimit && text != "" && assistantwire.GatewayQuotaText(text)
	task := false
	if gateway {
		st, _ := d.rows.Get(id)
		task = st.TaskExecution()
	}
	return W122ResultKinds(resumes, text, kind, gateway, task)
}

// FallbackFor resolves both the live hold and a possible cold-start marker
// at one owner boundary. Read the record before taking the process lock.
// A cleared live marker always overrides a saved copy awaiting persistence.
func (o *Owner) FallbackFor(d ModelRecords, id, launcher string, asked modelswitch.Execution) HeldModel {
	row, found := d.rows.Get(id)
	o.mu.Lock()
	defer o.mu.Unlock()
	held := o.heldLocked(id, launcher, asked)
	if !held.known {
		marker := o.markerLocked(id, row.ModelRecovery())
		held.execution = AfterRestart(held.execution, launcher, marker, assistantrecovery.NewColdState(row.Launcher(), row.Model(), row.ModelEffort(), row.ModelFingerprint(), found))
	}
	return held
}

// ModelForInput selects the model of a new turn. The manager owns the choice
// for protected conversations, even when an older connection left a fallback.
// A protected send without such a switch preserves shared gateway availability.
func (o *Owner) ModelForInput(ctx context.Context, d ModelRecords, id, launcher string, asked modelswitch.Execution, probe ModelProbe) HeldModel {
	st := d.ModelSession(id)
	if st.ProtectedTurn(asked) {
		o.mu.Lock()
		_, held := o.holds.held[id]
		changed := (held || o.markerLocked(id, st.recovery) != nil) && o.releaseMarkLocked(st, id, asked.Model)
		o.mu.Unlock()
		if changed {
			o.RecordMark(d, id)
			d.MarksChanged()
		}
		return HeldModel{execution: asked}
	}
	if asked.Strict || proto.IsExternalLauncher(launcher) {
		return HeldModel{execution: asked}
	}
	h := o.FallbackFor(d, id, launcher, asked)
	if o.ReturnFor(ctx, d, id, asked.Model, &h.execution, h.expired, probe) && o.ReleaseMark(d, id, h.execution.Model) {
		o.RecordMark(d, id)
		d.MarksChanged()
	}
	return h
}

// CommitModelChoice only runs after delivery. Declined input must leave the
// previous fallback intact, including the short-lived record of its refusal.
func (o *Owner) CommitModelChoice(d MarkRecords, id string, e modelswitch.Execution) {
	if !e.NewModelChoice {
		return
	}
	o.endFallback(d, id, true)
}

// ContextReplaced discards the refusal as well as the temporary model.
func (o *Owner) ContextReplaced(d MarkRecords, id string) { o.endFallback(d, id, false) }

func (o *Owner) endFallback(d MarkRecords, id string, keepRefusal bool) {
	st := d.ModelSession(id)
	o.mu.Lock()
	if keepRefusal {
		o.modelChosenLocked(id)
	} else {
		delete(o.holds.held, id)
	}
	marker := o.markerLocked(id, st.recovery)
	if marker != nil {
		o.setMarkLocked(id, nil)
	}
	o.mu.Unlock()
	if marker != nil {
		o.RecordMark(d, id)
		d.MarksChanged()
	}
}

// FinishModel ends the current chain on its result. Record the fallback only
// when the switched turn actually answered. A configured answer releases
// its unavailable keys and marker and installs its sticky hold in one
// transition. Persist after the connection releases its handover fence.
func (rs *Recoveries) FinishModel(o *Owner, d MarkRecords, p *Process, answered bool) (*Recovery, bool) {
	id, launcher := p.ID(), p.StartedWith().Launcher
	r, from, moved := rs.Over(id, launcher)
	if !answered || !moved {
		return r, false
	}
	to := p.Runs()
	opening := p.OpenedOn()
	configured := from.Model == to.Model
	var st W122ModelSession
	if configured {
		st = d.ModelSession(id)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := configured && o.releaseMarkLocked(st, id, from.Model)
	o.holdLocked(id, launcher, from, to, opening, time.Now())
	return r, changed
}
