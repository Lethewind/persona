package switchflow

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Moving a running terminal agent to another CLI (#5054, docs/integrations/claude-integration.md "Switching a running
// Agent to another engine", docs/protocol/protocol.md "Switching a running Agent to another engine"). It is the launcher
// switch of launcher.go with a launcher of another CLI: picked, it is kept as the session's pending switch, now naming
// the CLI it moves to (pending_switch.agent); the user's next message from the chat carries it out inside its turn. The
// agent is quit in its terminal and the other CLI started in the same shell, with the message behind a handoff of the
// conversation so far. When the conversation ran on that CLI before, the session it ran in then (the parked one) is
// resumed instead, with only what happened meanwhile in front of the message; one that cannot be resumed (another profile
// holds it, something has it open, its files are gone) gives way to a fresh session with the whole handoff.
//
// One conversation, one row: the session running it now carries its earlier stretches (Session.engine_history, kept in
// its state record), and the session list leaves out every session named there. They stay on disk, readable and
// resumable, and a switch back resumes the most recent one of that CLI.
//
// What fails is rolled back as a launcher switch is. A failed switch is dropped, and its message refused with nothing
// typed and its words kept by the client. Only a start that certainly never got the message falls back so: one that may
// have it ends the switch where it is, the message answered as not known to have gone, so it never runs twice
// (unconfirmed). The parked session is held as switching while the switch resumes it: no second writer of it starts.
//
// Only text goes over: a message with photos is refused (switch_unsupported) and the switch waits, rather than the photos
// being lost on the way. Effort is the one picked only (the CLIs' levels differ); the permission mode goes where the other
// CLI has it, and a read-only session stays read-only whatever either side ran in.

// Plan is what carrying out a switch to another CLI needs, all of it worked out before the agent is quit.
type Plan struct {
	site   Site
	source Source
	target Target
	leaves string // the CLIs, to a person
	takes  string
	// from and to are the CLIs; own is the launcher the session runs on, the one a rollback resumes it on.
	from, to, own, launcher string
	// cwd is the conversation's directory: where a fresh session of the other CLI starts.
	cwd string
	// legs are the conversation's earlier stretches, as the session's record has them.
	legs []proto.EngineLeg
	// parked is the earlier session of the other CLI that a switch back resumes ("" for a fresh one), its stretch's index
	// in legs and its own directory.
	parked    string
	parkedLeg int
	parkedCwd string
	// model is the model the handoff names: the one picked, else the one the launcher names for itself ("" when neither
	// says). A fresh session runs freshModel, the parked one resumeModel, both with effort.
	model              string
	freshModel, effort string
	resumeModel        string
}

// Launcher is the launcher picked, Folder the conversation's directory and Model the model a fresh session runs, "" for
// the launcher's own.
func (p *Plan) Launcher() string { return p.launcher }
func (p *Plan) Folder() string   { return p.cwd }
func (p *Plan) Model() string    { return p.freshModel }

// Move is one switch to another CLI being carried out: the session and its switch, the plan, the user's message and the
// two handoffs (full: the whole conversation; delta: what the parked session has not seen), how the agent ran and how
// the new one starts, and the record as it was.
type Move struct {
	id                string
	ps                proto.PendingSwitch
	plan              *Plan
	text, full, delta string
	mode              string
	ran               Ran
	backErr           error
	prev              record.View
	had               bool
	// legs are the history the new session carries: the plan's, then this session's stretch until the switch began.
	legs []proto.EngineLeg
	// native is the outgoing conversation's own id at its CLI, captured before the quit, when that is not the session's.
	native string
}

// What a CLI's start or return reads of a switch.

func (m *Move) ID() string                { return m.id }
func (m *Move) Pick() proto.PendingSwitch { return m.ps }
func (m *Move) Site() Site                { return m.plan.site }
func (m *Move) Own() string               { return m.plan.own }
func (m *Move) Folder() string            { return m.plan.cwd }
func (m *Move) Parked() string            { return m.plan.parked }
func (m *Move) ParkedFolder() string      { return m.plan.parkedCwd }
func (m *Move) Mode() string              { return m.mode }
func (m *Move) Ran() Ran                  { return m.ran }
func (m *Move) Native() string            { return m.native }
func (m *Move) Before() record.View       { return m.prev }
func (m *Move) Legs() []proto.EngineLeg   { return slices.Clone(m.legs) }

// Began is when the switch had the agent quit: whatever its starts made began after it.
func (m *Move) Began() time.Time { return m.legs[len(m.legs)-1].Until }

// FreshModel is what a fresh session runs, ResumeModel what the parked one does ("" for the launcher's own), and Effort
// the effort of either.
func (m *Move) FreshModel() string  { return m.plan.freshModel }
func (m *Move) ResumeModel() string { return m.plan.resumeModel }
func (m *Move) Effort() string      { return m.plan.effort }

// RestoreRecord puts the session's record back as it was before the starts wrote over it.
func (m *Move) RestoreRecord(records *record.Store) {
	records.UndoLaunchSwitch(m.id, m.prev.LaunchRestore(), m.had, m.plan.own)
}

// planMove checks the switch ps of session id to CLI ps.Agent and works out how to carry it out: the source answers
// leaving and coming back, the target its launcher, model and parked session.
func (f Flow) planMove(ctx context.Context, id string, ps proto.PendingSwitch) (*Plan, error) {
	to := ps.Agent
	cli := f.sessions.CLI(to)
	target := cli.target
	if target == nil || to == "" {
		return nil, fmt.Errorf("unknown engine %q", to)
	}
	if ps.Model != "" && !proto.ValidModelID(ps.Model) {
		return nil, fmt.Errorf("invalid model %q", ps.Model)
	}
	if err := target.CheckEffort(ps.Effort); err != nil {
		return nil, err
	}
	site, err := f.Site(ctx, id, true, EngineUnsupported)
	if err != nil {
		return nil, err
	}
	leaves := f.sessions.CLI(site.agent.Agent) // it has a source: Site let it through
	p := &Plan{site: site, source: leaves.source, target: target, leaves: leaves.title, takes: cli.title, from: leaves.Name(), to: to, launcher: ps.Launcher, parkedLeg: -1}
	if p.from == to {
		return nil, EngineUnsupported("it runs " + p.takes + " already")
	}
	own, known := p.source.Own(id)
	if !known {
		return nil, EngineUnsupported("Persona cannot tell which launcher it runs on (it did not start it), so it could not bring it back on it")
	}
	if err := p.source.VerifyOwn(ctx, own); err != nil {
		return nil, EngineUnsupported(err.Error())
	}
	p.own = own
	if p.cwd = p.source.Folder(id, site.agent); !isDir(p.cwd) {
		return nil, EngineUnsupported("Persona cannot tell which folder its conversation belongs to")
	}
	if err := target.CheckLauncher(ctx, ps.Launcher, ps.Model); err != nil {
		return nil, err
	}
	if st, ok := f.records.Get(id); ok {
		p.legs = slices.Clone(st.EngineHistory())
	}
	if p.freshModel, p.effort, err = target.Fresh(ctx, ps); err != nil {
		return nil, err
	}
	p.resumeModel = p.freshModel
	for k := len(p.legs) - 1; k >= 0; k-- {
		if p.legs[k].Agent != to {
			continue
		}
		parked, why := p.legs[k].SessionID, ""
		if p.parkedCwd, p.resumeModel, why = target.Parked(ctx, p, parked); why != "" {
			f.notResumed(id, p.takes, parked, why)
		} else {
			p.parked, p.parkedLeg = parked, k
		}
		break
	}
	p.model = firstNonEmpty(p.freshModel, ps.Model, f.sessions.LauncherModel(ps.Launcher))
	return p, nil
}

func (f Flow) notResumed(id, to, parked, why string) {
	f.log("session %s: its earlier %s session %s is not resumed (%s): a fresh one takes the conversation", id, to, parked, why)
}

// First is the switch session id waits with, read once for the turn of a message of the user's that carries it out: one
// kept with the record waits for the hub's copy of it after a node restart. One to another CLI is carried out here (Move,
// whose handled and err these are); within is one of its own CLI, for Apply, nil when none waits.
func (f Flow) First(ctx context.Context, id, pane, from, text string, photos bool) (within *proto.PendingSwitch, handled bool, err error) {
	_ = f.records.Loaded(ctx)
	ps := f.Pending(id)
	if ps == nil || ps.Agent == "" {
		return ps, false, nil
	}
	handled, err = f.Move(ctx, id, pane, from, *ps, text, photos)
	return nil, handled, err
}

// Move carries out session id's pending switch ps to another CLI before the user's message is typed, inside the send's
// turn (pane: the agent's; from: the CLI it runs). handled false leaves the message to go as always: a switch that no
// longer applies (too old, on that CLI already) is dropped, one of a busy agent waits. handled true: the switch was
// carried out and the message went in with it (nil), or the message is refused with nothing typed (a draft, photos, a
// failed switch, which is dropped).
func (f Flow) Move(ctx context.Context, id, pane, from string, ps proto.PendingSwitch, text string, photos bool) (handled bool, err error) {
	leaves, to := f.sessions.CLI(from), f.sessions.CLI(ps.Agent).title
	if ps.Agent == from || time.Since(ps.At) > MaxAge {
		f.log("session %s: switch to %s (launcher %s) picked %s dropped: on it already, or picked too long ago", id, to, ps.Launcher, ps.At.Format(time.RFC3339))
		f.put(id, nil)
		return false, nil
	}
	source := leaves.source
	waits := func(why string) (bool, error) {
		f.log("session %s: switch to %s waits (%s); the message goes to %s", id, to, why, leaves.title)
		return false, nil
	}
	if why := source.Busy(ctx, id); why != "" {
		return waits(why)
	}
	if photos {
		return true, refuse(proto.CodeSwitchUnsupported, "a switch to the other engine takes the message's text only: send the words first and the photos after "+
			"the switch, or pick the current engine again to send them now")
	}
	if err := f.terminals.Ready(ctx, pane, from, false); err != nil { // as for any message: nothing done, the switch waits
		return true, err
	}
	defer f.book.Mark(id)()
	m := &Move{id: id, ps: ps, text: text}
	if err := f.prepare(ctx, m); err != nil {
		f.log("session %s: switch to %s (launcher %s) dropped: %v", id, to, ps.Launcher, err)
		f.put(id, nil)
		return true, AsSwitchError(err, EngineUnsupported)
	}
	plan := m.plan
	m.prev, m.had = f.records.Get(id)
	m.ran = source.RanWith(id, m.prev)
	m.mode = f.sessions.StartMode(ps.Agent, m.ran.mode, m.prev.DispatchReadonly())
	if why, err := f.lastLook(ctx, id, pane, from, source); why != "" {
		return waits(why)
	} else if err != nil {
		return true, err
	}
	row := starting(id, plan.cwd, ps.Launcher, ps.Agent, plan.site.agent.WorkspaceID, m.had, &ps)
	row.SetEngineHistory(plan.legs)
	release, ok := f.occupy(id, row, Connection.NotifySessions)
	if !ok {
		f.log("session %s: switch to %s refused: another one is under way", id, to)
		return true, SwitchUnderWay()
	}
	defer release()
	defer f.holdParked(ctx, id, plan)()
	// From the first Ctrl+C on, on its own clock.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), acrossBudget)
	defer cancel()
	newID, err := f.carryOut(wctx, m)
	if err != nil {
		f.put(id, nil) // dropped: nothing tries it again by itself
		return true, err
	}
	f.settle(wctx, m, newID, true)
	f.log("session %s: the conversation now runs in %s session %s (launcher %s)", id, to, newID, ps.Launcher)
	return true, nil
}

// prepare works out everything m needs before the agent is quit: the plan, whether the agent could come back, and what
// the other CLI is told of the conversation.
func (f Flow) prepare(ctx context.Context, m *Move) (err error) {
	pctx, cancel := context.WithTimeout(ctx, ProbeWait)
	defer cancel()
	if m.plan, err = f.planMove(pctx, m.id, m.ps); err != nil {
		return err
	}
	p := m.plan
	m.backErr = p.source.CheckBack(pctx, m.id, p.own)
	if m.full, err = f.sessions.Handoff(p.legs, -1, m.id, p.from, p.to); err != nil {
		return err
	}
	if p.parked != "" {
		m.delta, err = f.sessions.Handoff(p.legs, p.parkedLeg, m.id, p.from, p.to)
	}
	return err
}

// holdParked holds the earlier session p resumes from before the first Ctrl+C until release: a message to it and the
// user's Resume of it wait, so no second writer of its conversation starts. One the user's Resume is starting right now,
// or that runs again by now, is not resumed: a fresh session takes the conversation.
func (f Flow) holdParked(ctx context.Context, id string, p *Plan) (release func()) {
	if p.parked == "" {
		return func() {}
	}
	parked, why := p.parked, "it is being started right now"
	if f.book.hold(parked) {
		// Looked at again once held: one resumed elsewhere since the plan goes to a fresh session at once.
		if why = f.parkedNow(ctx, p); why == "" {
			return func() { f.book.end(parked) }
		}
		f.book.end(parked)
	}
	f.notResumed(id, p.takes, parked, why)
	p.parked = ""
	return func() {}
}

// parkedNow says why the parked session of p is no longer to be resumed by the switch ("" when it is): it runs again, or
// its CLI's checks no longer pass.
func (f Flow) parkedNow(ctx context.Context, p *Plan) string {
	f.terminals.Refresh(ctx)
	if _, live := f.panes.View().AgentOK(p.parked); live {
		return "it runs again"
	}
	_, _, why := p.target.Parked(ctx, p, p.parked)
	return why
}

// carryOut quits the agent and starts the other CLI in the same shell, as m says: the parked session resumed when there
// is one, else (or when that does not come up) a fresh session; after a start that did not come up it clears the pane
// and brings the agent back on its own launcher (not when backErr says it cannot be). It returns the session running the
// conversation now, or the refusal that says how it ended. Only a start that certainly never got the message falls back:
// one that may have it ends the switch where it is, so the message never runs twice.
func (f Flow) carryOut(ctx context.Context, m *Move) (string, error) {
	p := m.plan
	leg, native := p.source.Departure(m.id, p.site.agent.PaneID)
	m.native = native
	m.legs = append(slices.Clone(p.legs), proto.EngineLeg{SessionID: leg, Agent: p.from, Until: time.Now().UTC()})
	f.book.carrying(m.id, leg)
	to := p.takes
	f.log("session %s: switching from %s (launcher %s) to %s (launcher %s, model %q) in %s", m.id, p.leaves, p.own, to, m.ps.Launcher,
		p.model, p.site.agent.PaneID)
	t := f.Terminal(m.id, leg, p.site, p.source.StillOpen)
	if err := t.Leave(ctx, "on "+p.own+" as before", nil); err != nil {
		return "", err
	}
	t.CarryTodo(ctx)
	if p.parked != "" {
		id, err := f.startLeg(ctx, t, m, &recordwire.Handoff{Text: m.delta, From: p.from, To: p.to, Model: p.model, Resumed: true})
		if err == nil {
			return id, nil
		}
		if sessionexec.MaybeDelivered(err) {
			return f.unconfirmed(ctx, m, id, "", err)
		}
		f.log("session %s: its earlier %s session %s did not come up (%v): a fresh one takes the conversation", m.id, to, p.parked, err)
		if err = t.Clear(ctx); err != nil {
			f.log("session %s: could not clear the terminal: %v", m.id, err)
			return "", refuse(proto.CodeSwitchFailedStopped, "the earlier %s session did not come up, and the terminal did not come back to a shell prompt: %v", to, err)
		}
	}
	fresh := &recordwire.Handoff{Text: m.full, From: p.from, To: p.to, Model: p.model}
	id, startErr := f.startLeg(ctx, t, m, fresh)
	if startErr == nil {
		return id, nil
	}
	if sessionexec.MaybeDelivered(startErr) {
		return f.unconfirmed(ctx, m, id, f.sessions.FirstMessage(fresh, m.text), startErr)
	}
	f.log("session %s: %s did not come up on launcher %s: %v", m.id, to, m.ps.Launcher, startErr)
	err := m.backErr
	if err == nil {
		if err = t.Clear(ctx); err == nil {
			sctx, cancel := t.Starting(ctx, p.cwd)
			err = p.source.ComeBack(sctx, m)
			cancel()
		}
	}
	if err != nil {
		f.log("session %s: could not bring the agent back on launcher %s: %v", m.id, p.own, err)
		return "", refuse(proto.CodeSwitchFailedStopped, "%s did not come up on launcher %s (%v), nor the agent again on %s (%v); it has stopped", to,
			m.ps.Launcher, startErr, p.own, err)
	}
	f.log("session %s: back on launcher %s", m.id, p.own)
	return "", refuse(proto.CodeSwitchFailed, "%s did not come up on launcher %s (%v); the agent is back on %s", to, m.ps.Launcher, startErr, p.own)
}

// startLeg starts the other CLI in the switch's pane with handoff h and the user's words as its first message: the parked
// session resumed (h.Resumed), else a fresh one. It returns the new session's id, "" for one that did not show. What it
// wrote of a session that certainly did not get the message is put back (Target.RecordIn), so the list does
// not leave out the session the switch comes back to; one that may have it keeps what the start wrote.
func (f Flow) startLeg(ctx context.Context, t *Terminal, m *Move, h *recordwire.Handoff) (string, error) {
	p, cwd := m.plan, m.plan.cwd
	if h.Resumed {
		cwd = p.parkedCwd
	}
	// The conversation's history goes on the new record.
	sctx, cancel := t.Starting(withEngineHistory(ctx, m.legs), cwd)
	defer cancel()
	parked := ""
	if h.Resumed {
		// Looked at again first: a resume of it already under way when the hold began (a message resuming it holds its
		// typing lock) is waited out, within the start's time, and one that has the conversation open by now, whatever
		// session its pane is listed as, is not resumed here.
		parked = p.parked
		if err := f.waitTurn(sctx, parked); err != nil {
			return parked, fmt.Errorf("a message to session %s is still going in: %w", parked, err)
		}
		if why := f.parkedNow(sctx, p); why != "" {
			return parked, fmt.Errorf("session %s is not resumed: %s", parked, why)
		}
	}
	undo := func() {}
	if record := p.target.RecordIn(p.site.agent.PaneID, parked); record != "" {
		before, had := f.records.Snapshot(record)
		undo = func() { f.records.UndoEngineSwitch(before, had, nil) }
	}
	id, err := p.target.StartLeg(sctx, m, h, cwd, f.sessions.FirstMessage(h, m.text))
	if err != nil && !sessionexec.MaybeDelivered(err) {
		undo()
	}
	return id, err
}

// waitTurn waits, within ctx, for whatever holds session id's input turn (a message going in, a resume of it) to let go
// of it, and lets go of it at once.
func (f Flow) waitTurn(ctx context.Context, id string) error {
	got := make(chan func(), 1)
	go func() { got <- f.turns.Writes().Take(id) }()
	select {
	case unlock := <-got:
		unlock()
		return nil
	case <-ctx.Done():
		go func() { (<-got)() }() // taken later: let go then
		return ctx.Err()
	}
}

// unconfirmed ends a switch whose start in the pane may have the user's message (err, delivered "unknown"): nothing more
// is pressed or typed there (another start would run the message twice, a rollback would leave the client offering the
// words again), and the message is answered as not known to have gone. When the session that start was for is known (id),
// the records say the conversation went on in it, as after a switch carried out. One that did not show (prompt: the
// message it was started with) is its CLI's to look for a while longer (Late). The pending switch is dropped by Move.
func (f Flow) unconfirmed(ctx context.Context, m *Move, id, prompt string, err error) (string, error) {
	to := m.plan.takes
	f.log("session %s: %s may have the message but did not show it in time (%v): the switch stops here", m.id, to, err)
	if id != "" {
		f.settle(ctx, m, id, true)
	} else {
		m.plan.target.Unseen(m, prompt)
	}
	return "", sessionexec.Uncertain(fmt.Errorf("%s started in the terminal with the message, but did not show in time that it took it: look at the terminal "+
		"before sending the message again (%v)", to, err))
}

// Late keeps looking, for at most wait, for the session a start of m made but did not show in time: look is one look, ""
// while it does not show. Until the returned run ends the switch is listed as waiting, a row of its own if need be. The
// session, once it shows, takes the conversation; a pane back at its shell (what was started has exited) ends the look.
func (f Flow) Late(m *Move, wait time.Duration, look func(context.Context) string) (run func()) {
	p := m.plan
	row := proto.Session{SessionID: m.id, Cwd: p.cwd, Launcher: p.own, Agent: p.from, Status: proto.StatusOffline, StartedByPersona: m.had, UpdatedAt: time.Now().UTC(),
		WorkspaceID: p.site.agent.WorkspaceID, SessionPending: &proto.SessionPending{PendingSwitch: new(m.ps)}}
	looked := f.book.looking(row, m.legs[len(m.legs)-1].SessionID)
	f.records.LeaveSwitchPane(m.id, p.site.agent.PaneID)
	return func() {
		defer func() { looked(); f.conn.NotifySessions() }()
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		for ctx.Err() == nil && !p.site.AtShell(ctx) {
			if id := look(ctx); id != "" {
				f.log("session %s: %s session %s came up late in %s: it takes the conversation", m.id, p.takes, id, p.site.agent.PaneID)
				f.settle(ctx, m, id, !f.tookUpAgain(m.id, m.Began()))
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

// tookUpAgain: session id, which a switch left at left, runs again or has a switch picked for it since: the user took it
// up, and what a late end of that switch writes leaves it as it is.
func (f Flow) tookUpAgain(id string, left time.Time) bool {
	_, live := f.panes.View().AgentOK(id)
	var picked time.Time
	ps := f.Pending(id)
	if ps != nil {
		picked = ps.At
	}
	return takenUp(live, picked, ps != nil, left)
}

// settle writes what a switch carried out leaves: the new session newID carries the conversation's history and no switch
// (a record made for it when it has none), and every restriction either session had; session m.id, now an earlier stretch
// of it, has neither history nor switch nor pane; the tab, when Persona opened it for m.id, is marked as the new
// session's. old false leaves the session switched away from as it is (a late one, found after the user took that
// session up again).
func (f Flow) settle(ctx context.Context, m *Move, newID string, old bool) {
	p := m.plan
	model, effort, mode := p.target.RecordedAs(m)
	if !f.records.SettleEngineSwitchTarget(newID, recordwire.SwitchTarget{Legs: m.legs, DispatchReadonly: m.prev.DispatchReadonly(),
		Boundary: m.prev.BoundaryConstraints(), Model: model, Effort: effort}) {
		// A session Persona has no record of (a parked one started elsewhere, a late one): one now, or the conversation's
		// chain would end at the session switched away from and both be rows.
		cwd := p.cwd
		if newID == p.parked {
			cwd = p.parkedCwd
		}
		f.records.RecordSwitchStart(newID, recordwire.SwitchStart{Pane: p.site.agent.PaneID, Launcher: m.ps.Launcher, Cwd: cwd, Model: model, Effort: effort, Mode: mode,
			Legs: m.legs, Readonly: m.prev.DispatchReadonly(), Boundary: proto.MergeBoundaryConstraints(f.records.BoundaryConstraints(newID), m.prev.BoundaryConstraints())})
	}
	if newID != m.id && old {
		f.records.ReleaseEngineSession(m.id, p.site.agent.PaneID)
	}
	if old {
		f.book.setPending(m.id, nil)
		p.source.Left(m)
	}
	p.target.AcceptedModel(m, newID)
	f.terminals.MoveTab(ctx, p.site, m.id, newID)
	f.conn.NotifySessions()
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return path != "" && err == nil && st.IsDir()
}
