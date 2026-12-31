package switchflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Moving a running agent to another launcher (#5035, docs/integrations/claude-integration.md "Switching a running Agent
// to another provider"). An agent takes its gateway, key and model from the environment it starts with, so no command
// typed into it changes them: it is quit and the same conversation resumed through the other launcher, in the same
// terminal. That happens with the user's next message from the chat, not when the provider is picked:
//
//   - Pick checks a launcher other than the session's own and keeps it as the session's pending switch
//     (Session.pending_switch); the session's own launcher drops one that waits. A pick made against a launcher the
//     session no longer runs on (from) is refused as stale. Nothing is quit or typed then.
//   - The next message with apply_switch carries it out inside its turn (Apply, Move). While the agent works, waits for
//     the user, starts or has background work a quit would end, the message goes on its launcher as always and the switch
//     waits for a later one. Otherwise everything is worked out first (the launcher's checks, the conversation's
//     directory, the model to run, how to come back), the agent is looked at once more, and only then quit; once only a
//     shell is in front and nothing has the conversation open any more, the launcher's command runs in that shell. Then
//     the message is typed to the new agent. Meanwhile the session is listed as starting: messages and the user's Resume
//     wait for it, stop and archive refuse.
//   - A switch that fails is dropped, whatever failed, so nothing tries it again by itself; nothing of the message is
//     typed. A start that did not come up has its pane cleared of what it left and the agent resumed on its own launcher
//     in the same shell (switch_failed); when even that does not come up, the agent has stopped (switch_failed_stopped):
//     Resume on its terminal page brings it back on its own launcher.
//
// The pending switch is kept in the session's state record (the hub's Postgres): a node restart neither drops it nor
// carries it out without a message. A session Persona did not start has no record and gets none for this (a record means
// "Persona started it", docs/lessons/agents.md): its switch waits in the book, and a node restart forgets it.

// Picked is a pick that was taken: what it did, and how it is taken back when the rest of its request fails.
type Picked struct {
	f       Flow
	id      string
	waits   bool // a switch waits for the next message; else the pick named the session's own launcher
	changed bool
	ps      proto.PendingSwitch
	before  *proto.PendingSwitch
	model   *recordwire.QueuedModel
}

// Waits: the pick is a switch that waits for the next message. Changed: something the session waits with changed.
func (p Picked) Waits() bool   { return p.waits }
func (p Picked) Changed() bool { return p.changed }

// Undo puts back what waited before the pick, unless another one was made since.
func (p Picked) Undo() {
	defer p.f.turns.Writes().Take(p.id)()
	if cur := p.f.Pending(p.id); cur == nil || *cur != p.ps {
		return
	}
	// What waited is back before the pick goes, and the list is told once: it never shows neither.
	if p.before != nil {
		p.f.set(p.id, p.before)
	}
	if p.model != nil {
		p.f.QueueModel(p.id, p.model)
	}
	if p.before == nil {
		p.f.set(p.id, nil)
	}
	p.f.conn.NotifySessions()
}

// Pick takes a pick of launcher for session id (from: the launcher the client saw the session on, "" from an older
// client). One other than the session's own is a switch to it: checked, then kept as the session's pending switch with
// the model and effort. The session's own launcher drops a switch that waits.
func (f Flow) Pick(ctx context.Context, id, launcher, from, model, effort string) (Picked, error) {
	if f.sessions.Held(id).any(HeldByGuest) { // also its own launcher, which takes no checks
		return Picked{}, SwitchUnsupported(guestKeeps)
	}
	ps := proto.PendingSwitch{Launcher: launcher, Model: strings.TrimSpace(model), Effort: effort}
	// The checks run a login shell, ask the hub for a provider's secrets, read the launcher's models: not while holding
	// up the session's messages.
	checked := false
	if own, _ := f.Own(id); launcher != own || f.off(id) {
		if err := f.check(ctx, id, &ps); err != nil {
			return Picked{}, err
		}
		checked = true
	}
	// A switch being carried out right now (from the moment a message takes it up) takes minutes: the pick is refused
	// at once rather than held past the hub's wait, and made again against what the agent runs on then.
	if f.UnderWay(id) {
		return Picked{}, refuse(proto.CodeSwitchStale, "the agent is being started again (a launcher switch, a resume): pick again once it runs")
	}
	// One at a time with the messages: one carrying a switch out writes the record anew, and would drop a pick made
	// meanwhile; this one waits for it, and is then taken against the launcher the agent runs on by then.
	defer f.turns.Writes().Take(id)()
	own, _ := f.Own(id)
	// Off its launcher (again by then: a switch carried out meanwhile puts it back on), picking that launcher is the
	// switch back to it, unless a switch to another one waits: that pick cancels it, as it does for an agent on it.
	waiting := f.Pending(id)
	var waitingLauncher string
	if waiting != nil {
		waitingLauncher = waiting.Launcher
	}
	switch decidePick(launcherPick{OwnLauncher: own, FromLauncher: from, Requested: launcher,
		OffLauncher: f.off(id), Checked: checked, HasWaiting: waiting != nil, WaitingLauncher: waitingLauncher}) {
	case pickStale:
		return Picked{}, refuse(proto.CodeSwitchStale, "the session runs on launcher %s now, not %s", own, cmp.Or(from, launcher))
	case pickCancels:
		if waiting != nil {
			f.put(id, nil)
			f.log("session %s: launcher switch cancelled", id)
		}
		return Picked{changed: waiting != nil}, nil
	}
	queued := f.QueuedModel(id)
	ps.At = time.Now().UTC()
	f.put(id, &ps)
	f.log("session %s: switch to launcher %s (engine %q, model %q, effort %q) waits for the next message", id, launcher, ps.Agent, ps.Model, effort)
	return Picked{f: f, id: id, waits: true, changed: true, ps: ps, before: waiting, model: queued}, nil
}

// check works out the switch ps of session id as carrying it out would, and names the CLI it moves to in ps.
func (f Flow) check(ctx context.Context, id string, ps *proto.PendingSwitch) error {
	to, err := f.across(ctx, id, ps.Launcher)
	if err != nil {
		return err
	}
	if ps.Agent = to; to != "" {
		_, err = f.planMove(ctx, id, *ps)
	} else {
		_, err = f.planLauncher(ctx, id, *ps)
	}
	return err
}

// across is the CLI a pick of launcher for session id moves it to when that is another one, "" for a switch within its
// own (planLauncher, which refuses a session of any CLI that cannot, and one that is not running).
func (f Flow) across(ctx context.Context, id, launcher string) (string, error) {
	a, live := f.panes.View().AgentOK(id)
	if !live {
		return "", nil
	}
	from := f.sessions.CLI(a.Agent).Name()
	if from == "" {
		return "", nil
	}
	to, err := f.sessions.LauncherCLI(ctx, launcher)
	if err != nil {
		return "", err
	}
	if f.sessions.CLI(to).target == nil || to == from {
		return "", nil
	}
	return to, nil
}

// cliOf is the CLI session id's live agent runs, the default one's when it is not running.
func (f Flow) cliOf(id string) CLI {
	a, _ := f.panes.View().AgentOK(id)
	return f.sessions.CLI(a.Agent)
}

// Own is the launcher session id runs on, as its CLI says it, and whether that is known; one no Source answers for has
// its record's.
func (f Flow) Own(id string) (string, bool) {
	if source := f.cliOf(id).source; source != nil {
		return source.Own(id)
	}
	if st, ok := f.records.Get(id); ok && st.Launcher() != "" {
		return st.Launcher(), true
	}
	return unansweredLauncher, false
}

// unansweredLauncher is what a session that no Source answers for, and no record names a launcher of, is taken to run on.
const unansweredLauncher = "codex"

// off: session id's agent was not started with its launcher's command (a terminal host's bare resume): it does not run
// on its own launcher, and picking that one may be a switch back to it, checked like any other.
func (f Flow) off(id string) bool {
	relaunch := f.sessions.CLI("").relaunch
	return relaunch.Off(id)
}

// QueuedModel is the model pick session id waits with, nil when none: its record's, else the picks' own.
func (f Flow) QueuedModel(id string) *recordwire.QueuedModel {
	if st, ok := f.records.Get(id); ok && st.PendingModel() != nil {
		return st.PendingModel()
	}
	return f.picks.Queued(id)
}

// QueueModel keeps q as the model pick session id waits with (nil: none), in place of a switch that waits. Called with
// the session's input turn held.
func (f Flow) QueueModel(id string, q *recordwire.QueuedModel) {
	if f.records.QueueModel(id, q) {
		f.picks.Queue(id, nil)
	} else {
		f.picks.Queue(id, q)
	}
	if q != nil && q.Error == "" {
		f.book.setPending(id, nil)
	}
}

// launcherPlan is what carrying out a switch within one CLI needs, all of it worked out before the agent is quit.
type launcherPlan struct {
	site Site
	cli  CLI
	// cwd is the conversation's directory: the one its transcript's project folder is named after.
	cwd string
	// forward is what the agent starts with on the new launcher: the model picked, else the launcher's default.
	forward Relaunch
}

// planLauncher checks the switch ps of session id and works out how to carry it out: the session, then what its CLI says
// about the launcher picked.
func (f Flow) planLauncher(ctx context.Context, id string, ps proto.PendingSwitch) (*launcherPlan, error) {
	if ps.Model != "" && !proto.ValidModelID(ps.Model) {
		return nil, fmt.Errorf("invalid model %q", ps.Model)
	}
	if err := f.sessions.CLI("").target.CheckEffort(ps.Effort); err != nil {
		return nil, err
	}
	site, err := f.Site(ctx, id, false, SwitchUnsupported)
	if err != nil {
		return nil, err
	}
	p := &launcherPlan{site: site, cli: f.sessions.CLI(site.agent.Agent)}
	p.cwd, p.forward, err = p.cli.relaunch.PlanLauncher(ctx, id, site, ps) // it has one: Site let it through
	return p, err
}

// Apply carries out session id's pending switch ps within its CLI before the user's message is typed, inside the send's
// turn, and returns the pane the message goes to, and whether the switch was carried out. A switch that waits (a busy
// agent) or no longer applies (too old, the launcher the agent runs on by now) leaves the message to go as always; one
// that fails is dropped and refuses the message with nothing typed. now (the assistant's switch_now): one that would
// wait is dropped and refuses the message instead.
func (f Flow) Apply(ctx context.Context, id, pane string, ps proto.PendingSwitch, now bool) (string, bool, error) {
	source := f.cliOf(id).source
	own, _ := source.Own(id)
	if ps.Launcher == own && !f.off(id) || time.Since(ps.At) > MaxAge { // off its own: a switch back
		f.log("session %s: switch to launcher %s picked %s dropped: on it already, or picked too long ago", id, ps.Launcher, ps.At.Format(time.RFC3339))
		f.put(id, nil)
		return pane, false, nil
	}
	waits := func(why string) (string, bool, error) {
		if now {
			return "", false, f.Dropped(id, refuse(proto.CodeSwitchBusy, "session %s cannot switch to launcher %s now: %s. Nothing was typed, and the switch was dropped",
				id, ps.Launcher, why))
		}
		f.log("session %s: switch to launcher %s waits (%s); the message goes on %s", id, ps.Launcher, why, own)
		return pane, false, nil
	}
	if why := source.Busy(ctx, id); why != "" {
		return waits(why)
	}
	// From here until it ends, picks and stops are refused at once (UnderWay): the checks below take up to a minute
	// before the session is listed as starting.
	defer f.book.Mark(id)()
	pctx, cancel := context.WithTimeout(ctx, ProbeWait)
	plan, err := f.planLauncher(pctx, id, ps)
	var backErr error // why the agent could not be brought back on its own launcher
	if err == nil {
		backErr = source.CheckBack(pctx, id, own)
	}
	cancel()
	if err != nil {
		f.log("session %s: switch to launcher %s dropped: %v", id, ps.Launcher, err)
		f.put(id, nil)
		return "", false, AsSwitchError(err, SwitchUnsupported)
	}
	prev, had := f.records.Get(id)
	ran := source.RanWith(id, prev)
	why, err := f.lastLook(ctx, id, pane, plan.cli.name, source)
	if why != "" {
		return waits(why)
	}
	if err != nil {
		if now {
			f.Drop(id, err)
		}
		return "", false, err // as for any message: nothing done, the switch waits (the assistant's is dropped)
	}
	release, ok := f.occupy(id, starting(id, plan.cwd, ps.Launcher, plan.cli.name, plan.site.agent.WorkspaceID, had, &ps), Connection.NotifySessions)
	if !ok {
		f.log("session %s: switch to launcher %s refused: another one is under way", id, ps.Launcher)
		return "", false, SwitchUnderWay() // not typed into a pane that one is quitting and starting again
	}
	// last: what the switch wrote is written by then, here or by the connection serving now.
	defer release()
	// From the first Ctrl+C on, on its own clock: a caller that goes away (a hub redeploy ends the connection) must not
	// leave the agent half switched.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Budget)
	defer cancel()
	forward := NewRan(ran.mode, cmp.Or(ps.Effort, ran.effort), plan.forward, ran.back)
	f.log("session %s: switching from launcher %s to %s (model %q) in %s", id, own, ps.Launcher, plan.forward.ModelName(), plan.site.agent.PaneID)
	newPane, err := f.replace(wctx, replacement{id: id, own: own, to: ps.Launcher, cwd: plan.cwd, site: plan.site, cli: plan.cli, forward: forward, back: ran,
		backErr: backErr, prev: prev, had: had, target: "on launcher " + ps.Launcher, home: "on " + own, stays: "on " + own + " as before", returned: "it is back on " + own})
	if err != nil {
		f.put(id, nil) // dropped: nothing tries it again by itself
		return "", false, err
	}
	f.records.QueueLauncher(id, nil) // the start's new record still has the one it was carried over with
	f.book.setPending(id, nil)
	f.conn.NoteSwitchedModel(id, ps)
	f.conn.NotifySessions()
	if to := f.book.Serving(); to != nil && to != f.conn { // what that connection's list shows meanwhile
		to.NoteModes(id, forward.mode, forward.effort)
		to.NoteSwitchedModel(id, ps)
	}
	f.log("session %s: now on launcher %s", id, ps.Launcher)
	return newPane, true, nil
}

// lastLook is the one just before the first Ctrl+C: the checks took a while, and a turn may have started (a background
// task reporting back, a wakeup), a dialog come up or someone typed at the computer meanwhile. why says what keeps the
// agent busy, err why its box cannot take a message.
func (f Flow) lastLook(ctx context.Context, id, pane, agent string, source Source) (why string, err error) {
	if why := source.Busy(ctx, id); why != "" {
		return why, nil
	}
	return "", f.terminals.Ready(ctx, pane, agent, true)
}

// replacement is one agent started again in its pane by its own CLI: on launcher to as forward, else back on own as
// back, unless backErr says it cannot be. prev is its record as it was, had whether there was one.
type replacement struct {
	id, own, to, cwd string
	site             Site
	cli              CLI
	forward, back    Ran
	backErr          error
	prev             record.View
	had              bool
	// target, home, stays and returned word the refusals: how it was to come up, how it comes back, how it runs on when it
	// did not quit, and that it did come back.
	target, home, stays, returned string
	before                        func() error
}

// replace quits the agent and starts it again in the same shell as r.forward. After a start that did not come up it
// clears the pane and resumes the agent as r.back, putting the record back as it was (or, when there was none, the one
// the starts made, naming its own launcher). It returns the pane the agent runs in, or the refusal that says how it
// ended.
func (f Flow) replace(ctx context.Context, r replacement) (string, error) {
	t := f.Terminal(r.id, r.id, r.site, r.cli.source.StillOpen)
	if err := t.Leave(ctx, r.stays, r.before); err != nil {
		return "", err
	}
	start := func(launcher string, as Ran) (string, error) {
		sctx, cancel := t.Starting(ctx, r.cwd)
		defer cancel()
		return r.cli.relaunch.Relaunch(sctx, r.id, launcher, r.cwd, r.site.agent.WorkspaceID, as)
	}
	pane, startErr := start(r.to, r.forward)
	if startErr == nil {
		return pane, nil
	}
	f.log("session %s: the agent did not come up %s: %v", r.id, r.target, startErr)
	restore := r.prev.LaunchRestore()
	f.records.UndoLaunchSwitch(r.id, restore, r.had, r.own) // what the start wrote over: a Resume brings back the launcher it ran on
	err := r.backErr
	if err == nil {
		// What the start left in front (an agent stopped on a sign-in screen of the new launcher's directory) goes first.
		if err = t.Clear(ctx); err == nil {
			_, err = start(r.own, r.back)
			f.records.UndoLaunchSwitch(r.id, restore, r.had, r.own) // the start wrote a new record, whether it came up or not
		}
	}
	if err != nil {
		f.log("session %s: could not bring the agent back %s: %v", r.id, r.home, err)
		return "", refuse(proto.CodeSwitchFailedStopped, "the agent did not come up %s (%v), nor again %s (%v); it has stopped", r.target, startErr, r.home, err)
	}
	f.log("session %s: back %s", r.id, r.home)
	return "", refuse(proto.CodeSwitchFailed, "the agent did not come up %s (%v); %s", r.target, startErr, r.returned)
}

// ReadyNow checks a message with switch_now (the assistant's agent_switch, #5973) before anything else in its turn: a
// switch to another launcher of the session's own CLI waits (the one the assistant just picked). unfit says why the
// session itself cannot ("" when it can). Otherwise it is refused with nothing typed, and a switch that waited is
// dropped: a message that would go on the launcher the agent runs on, or a switch left for the user's next message, is
// what switch_now is there to rule out.
func (f Flow) ReadyNow(ctx context.Context, id string) (*proto.PendingSwitch, error) {
	if why := f.unfitNow(id); why != "" {
		return nil, f.Dropped(id, refuse(proto.CodeSwitchUnsupported, "%s", why))
	}
	_ = f.records.Loaded(ctx)
	ps := f.Pending(id)
	if ps == nil {
		own, _ := f.Own(id)
		return nil, refuse(proto.CodeSwitchStale, "no switch waits for session %s (on launcher %s now): pick it again", id, own)
	}
	if ps.Agent != "" {
		return nil, f.Dropped(id, refuse(proto.CodeSwitchOtherAgent, "launcher %s runs %s: switch_now moves an agent only to another Claude Code launcher", ps.Launcher, ps.Agent))
	}
	return ps, nil
}

// Idle carries out session id's waiting switch (the one the assistant's batch switch just picked, #6008) with no
// message, as switch_now carries one out with a message: the agent is quit and resumed on the new launcher in the same
// terminal, and waits there, idle, for whatever message comes next. Whatever keeps it from going now refuses it with
// nothing typed and drops the switch; so does a failed switch, as for a message. A session that is not running, with
// launcher given (from: the one the caller saw it on), is pointed at that launcher instead (Retarget). Called with the
// session's input turn held.
func (f Flow) Idle(ctx context.Context, id, launcher, from, model string) error {
	held := f.sessions.Held(id)
	if held.any(HeldByVisitor) {
		return SwitchUnsupported("visitor sessions cannot switch launchers")
	}
	if _, live := f.panes.View().AgentOK(id); !live && launcher != "" && !held.any(HeldByAppServer) {
		return f.Retarget(ctx, id, launcher, from, model)
	}
	ps, err := f.ReadyNow(ctx, id)
	if err != nil {
		return err
	}
	pane, err := f.terminals.Front(ctx, id)
	if err != nil {
		return f.Dropped(id, refuse(proto.CodeSwitchUnsupported, "session %s is not running in one of Persona's terminals: there is no agent to switch (%v)", id, err))
	}
	if err := f.terminals.Ready(ctx, pane, f.cliOf(id).name, true); err != nil {
		return f.Dropped(id, err)
	}
	_, switched, err := f.Apply(ctx, id, pane, *ps, true)
	if err != nil {
		return err
	}
	if !switched { // picked too long ago, or the launcher it runs on by now: dropped
		own, _ := f.Own(id)
		return refuse(proto.CodeSwitchStale, "the switch of session %s to launcher %s no longer applies (it runs on %s)", id, ps.Launcher, own)
	}
	return nil
}

// Retarget points session id, which is not running, at launcher (and model, else the launcher's default as a switch
// takes it): its record names them, so its next Resume, or the message that resumes it, brings it back there. Nothing
// starts now. The same checks as a switch; from names the launcher it runs on (switch_stale otherwise). Only a session
// Persona keeps a record of: one it did not start resumes as it would anyway.
func (f Flow) Retarget(ctx context.Context, id, launcher, from, model string) error {
	if model != "" && !proto.ValidModelID(model) {
		return fmt.Errorf("invalid model %q", model)
	}
	if why := f.sessions.Held(id).keeps(false); why != "" {
		return SwitchUnsupported(why)
	}
	if _, had := f.records.Get(id); !had {
		return SwitchUnsupported("Persona keeps no record of how it was started, so its Resume cannot be pointed at another launcher")
	}
	own, _ := f.Own(id)
	if from != "" && from != own {
		return refuse(proto.CodeSwitchStale, "the session is on launcher %s now, not %s", own, from)
	}
	if launcher == own && model == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, ProbeWait)
	defer cancel()
	model, err := f.cliOf(id).relaunch.PlanStopped(pctx, id, launcher, model)
	if err != nil {
		return err
	}
	f.records.RetargetStoppedLauncher(id, launcher, model)
	f.conn.NotifySessions()
	f.log("session %s: not running; its Resume now uses launcher %s (model %q), not %s", id, launcher, model, own)
	return nil
}

// Dropped drops session id's waiting switch and returns err, which refused a message with switch_now.
func (f Flow) Dropped(id string, err error) error {
	f.Drop(id, err)
	return err
}

// Drop drops session id's waiting switch after a message with switch_now was refused (why): the assistant picked it for
// this message only, so it must not wait for the user's next one.
func (f Flow) Drop(id string, why error) {
	if f.Pending(id) == nil {
		return
	}
	f.log("session %s: switch dropped: the assistant's switch_now message was refused: %v", id, why)
	f.put(id, nil)
}
