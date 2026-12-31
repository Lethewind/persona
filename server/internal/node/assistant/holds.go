package assistant

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// HoldDuration is how long messages asking for the model a recovery moved away from stay on its fallback. A
	// compaction ends it sooner, as does any other model picked.
	HoldDuration = assistantrecovery.HoldDuration
	// RefusalSticky is how soon after a fallback answered a repeated refusal skips the same-model retry.
	RefusalSticky = assistantrecovery.RefusalSticky
)

// Choice projects an execution identity onto the node-free policy value.
func Choice(e modelswitch.Execution) assistantrecovery.Choice {
	return assistantrecovery.NewChoice(e.Model, e.Effort, e.UseEffort, e.Fingerprint)
}

// SameChoice reports whether two requests ask for the same model identity.
func SameChoice(a, b modelswitch.Execution) bool {
	return assistantrecovery.SameChoice(Choice(a), Choice(b))
}

// hold is a conversation's last model switch that answered: on launcher, away from what it was asked to run (from) to
// the model that answered (to, on its opening record), at at. until ends it, zero once over. A refusal sticks to a
// conversation, so without it the next message would go back to the refused model and restart the process twice (#3788).
type hold struct {
	launcher string
	from, to modelswitch.Execution
	opening  *record.OpeningRecord
	at       time.Time
	until    time.Time
}

// Holds is what an ended connection knows of its conversations' models, for the next one: a restart of the hub must not
// move them back onto a model that refused or does not exist. The zero Holds is nothing.
type Holds struct {
	held        map[string]hold
	unavailable map[string]time.Time // by launcher and model, until when
}

// Add has h know what later knows too; later wins.
func (h *Holds) Add(later Holds) {
	if h.held == nil {
		h.held = map[string]hold{}
	}
	if h.unavailable == nil {
		h.unavailable = map[string]time.Time{}
	}
	maps.Copy(h.held, later.held)
	maps.Copy(h.unavailable, later.unavailable)
}

// HeldModel is what a message runs on (Owner.Held).
type HeldModel struct {
	execution modelswitch.Execution
	opening   *record.OpeningRecord
	fallback  bool
	expired   bool
	known     bool
}

// Execution is the model to run, and the opening record of the process that answered on it when it is the fallback's.
func (m HeldModel) Execution() (e modelswitch.Execution, opening *record.OpeningRecord, fallback bool) {
	return m.execution, m.opening, m.fallback
}

// Expired: a hold for this exact request ended by its age. None after a restart, and another model chosen, are not that.
func (m HeldModel) Expired() bool { return m.expired }

// Hold keeps conversation id on to, which answered at at after a recovery moved it away from from.
func (o *Owner) Hold(id, launcher string, from, to modelswitch.Execution, opening *record.OpeningRecord, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.holdLocked(id, launcher, from, to, opening, at)
}

func (o *Owner) holdLocked(id, launcher string, from, to modelswitch.Execution, opening *record.OpeningRecord, at time.Time) {
	o.holds.Add(Holds{held: map[string]hold{id: {launcher: launcher, from: from, to: to, opening: opening, at: at, until: at.Add(HoldDuration)}}})
}

// Held is what conversation id's message asking for asked on launcher runs on: the fallback while its hold lasts and the
// message asks for the model the switch moved away from, else what it asks for. Another model asked for leaves the hold
// as it is; it ends once that choice's input went in (CommitModelChoice).
func (o *Owner) Held(id, launcher string, asked modelswitch.Execution) HeldModel {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.heldLocked(id, launcher, asked)
}

func (o *Owner) heldLocked(id, launcher string, asked modelswitch.Execution) HeldModel {
	asked.NewModelChoice = false
	h, ok := o.holds.held[id]
	if !ok {
		return HeldModel{execution: asked}
	}
	m := HeldModel{execution: asked, known: true}
	d := assistantrecovery.ClassifyHold(assistantrecovery.NewHold(h.launcher, Choice(h.from), h.at, h.until), launcher, Choice(asked), time.Now())
	switch {
	case d.DeleteHold():
		delete(o.holds.held, id)
		m.expired = true // age does not turn this exact old request into a cold restart
	case d.Aged():
		m.execution.NewModelChoice = true
	case d.NaturalExpiry() || d.NewChoice():
		m.expired, m.execution.NewModelChoice = d.NaturalExpiry(), d.NewChoice()
	default:
		m.execution, m.opening, m.fallback = h.answering(asked), h.opening, true
	}
	return m
}

// answering is the fallback for the message that asked for asked. The hold selects a model, never the authorization of
// the turn it came from: whose message it is, and what it may do, stay the message's own.
func (h hold) answering(asked modelswitch.Execution) modelswitch.Execution {
	e := h.to
	e.Origin, e.OriginKnown = asked.Origin, asked.OriginKnown
	e.Supervision = asked.Supervision
	e.IsMain, e.Public, e.Interject, e.Ultracode = asked.IsMain, asked.Public, asked.Interject, asked.Ultracode
	e.SupervisionInstructions, e.SupervisionRole, e.StyleInstructions = asked.SupervisionInstructions, asked.SupervisionRole, asked.StyleInstructions
	e.NewModelChoice, e.PersistedModel, e.FromRecovery = false, false, true
	return e
}

// AfterRestart is asked for a conversation without a hold: a restart of the node loses the holds, and only the marker of
// the switch is left (MarkOf), and what else the session's record says. Asked for
// another model than the marker says it was moved from, or on another launcher than the session ran on, it is a new choice.
func AfterRestart(asked modelswitch.Execution, launcher string, marker *proto.ModelRecovery, session assistantrecovery.ColdState) modelswitch.Execution {
	if assistantrecovery.Switched(marker) {
		_, _, asked.NewModelChoice = assistantrecovery.ReconstructCold(marker, Choice(asked), launcher, session)
	}
	return asked
}

// modelChosenLocked ends conversation id's hold: another model was chosen and its input went in. A recent one still keeps a
// repeated refusal from spending its same-model retry again.
func (o *Owner) modelChosenLocked(id string) {
	if h, ok := o.holds.held[id]; ok && time.Since(h.at) < RefusalSticky {
		h.until = time.Time{}
		o.holds.held[id] = h
		return
	}
	delete(o.holds.held, id)
}

// Holding: conversation id has a hold, over or not.
func (o *Owner) Holding(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.holds.held[id]
	return ok
}

// LeaveHolds takes what this connection knows for the next one.
// The marks stay behind: the next connection reads them from the sessions' records.
func (o *Owner) LeaveHolds() Holds {
	o.mu.Lock()
	defer o.mu.Unlock()
	left := o.holds
	o.holds, o.marks = Holds{}, nil
	return left
}

// TakeHolds goes on from what an earlier connection left.
func (o *Owner) TakeHolds(left Holds) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.holds.Add(left)
}

// ModelUnavailable has later chains and starts pass over model on launcher for a while: at at its gateway did not serve
// it.
func (o *Owner) ModelUnavailable(launcher string, at time.Time, names ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, model := range names {
		o.unavailableLocked(launcher, model, at)
	}
}

func (o *Owner) unavailableLocked(launcher, model string, at time.Time) {
	if model != "" {
		o.holds.Add(Holds{unavailable: map[string]time.Time{
			assistantrecovery.UnavailableKey(launcher, model): at.Add(assistantrecovery.UnavailableDuration)}})
	}
}

// RouteUnavailable is ModelUnavailable for a model and what its launcher resolves it to. A hold of conversation id on
// that model ends with it.
func (o *Owner) RouteUnavailable(id, launcher, model, resolved string, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unavailableLocked(launcher, model, at)
	o.unavailableLocked(launcher, resolved, at)
	if h, ok := o.holds.held[id]; ok && h.launcher == launcher && h.to.Model == model {
		delete(o.holds.held, id)
	}
}

// servedAgainLocked ends conversation id's hold and forgets that launcher did not serve the configured model that marker says
// it was moved away from.
func (o *Owner) servedAgainLocked(id, launcher, configured string, marker *proto.ModelRecovery) {
	delete(o.holds.held, id)
	for _, k := range assistantrecovery.DropUnavailableKeys(o.holds.unavailable, launcher, configured, marker) {
		delete(o.holds.unavailable, k)
	}
}

// Refused: conversation id moved off a model of launcher a short while ago, and asked is for that model or for the
// fallback it is held on. from is what the user's setting asks for: a refusal now goes on to the next model at once.
func (o *Owner) Refused(id, launcher string, asked modelswitch.Execution) (from modelswitch.Execution, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	h, ok := o.holds.held[id]
	if !ok || h.launcher != launcher || time.Since(h.at) >= RefusalSticky || !SameChoice(asked, h.from) && !SameChoice(asked, h.to) {
		return modelswitch.Execution{}, false
	}
	return h.from, true
}

// Unavailable: launcher was found not to serve model a short while ago. suffix is what a launcher adds to a model's
// name for its large window.
func (o *Owner) Unavailable(launcher, model, suffix string) bool {
	if launcher == "" || model == "" {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	found, expired := assistantrecovery.UnavailableLookup(o.holds.unavailable, launcher, model, suffix, time.Now())
	for _, k := range expired {
		delete(o.holds.unavailable, k)
	}
	return found
}

// PassOver marks in used the models launcher is known not to serve now.
func (o *Owner) PassOver(launcher string, used map[string]bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	for _, k := range assistantrecovery.ExpiredUnavailableKeys(o.holds.unavailable, now) {
		delete(o.holds.unavailable, k)
	}
	maps.Copy(used, assistantrecovery.LauncherUnavailableModels(o.holds.unavailable, launcher, now))
}
