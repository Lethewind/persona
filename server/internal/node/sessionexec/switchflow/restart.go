package switchflow

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A permission mode a running agent cannot reach (#6476). Claude Code puts bypassPermissions in its shift+tab cycle only
// when it was started with a bypass flag: for any other process no key reaches it. Picking Allow All for such an agent is
// not refused; a restart is queued instead: once the agent's turn is over the agent is quit and the same conversation
// resumed in the same terminal, on the launcher and model it runs on, in the mode picked. Nothing running is interrupted:
// a busy agent keeps its turn, and the restart waits.
//
//   - The row says it waits (Session.bypass_pending) and keeps the mode it still runs in; the apps say the session will
//     restart to apply it. The session list starts it once the row is idle (RestartRow). It takes its turn at the input as
//     a message does, so a message sent meanwhile goes to the restarted agent, and while it restarts the row is listed as
//     starting: messages and the user's Resume wait for it.
//   - A draft in the box or a dialog in front puts it off (retried after RestartRetry, doubling); nothing is typed over
//     what someone types at the computer.
//   - Picking any other mode before it ran drops it (picking the mode it still runs in calls it off: cancelled, not
//     replaced, #11089); so does a restart that failed (the agent is resumed in the mode it had when the new start did
//     not come up), and a pick older than RestartMaxAge.
//   - It belongs to the process it was picked for (#10296), and goes once that process has exited or the session runs in
//     another one: one that resumes the conversation later was never chosen for Allow All.
//   - What became of it goes to the manager as a session.mode_restart event, kept with the session's mode changes (#10297).

// Restarter is a CLI whose agent has to start again to take a mode no key reaches.
type Restarter interface {
	// Turn takes session id's input turn as a message does.
	Turn(ctx context.Context, id string) (release func(), err error)
	// Process is the process session id's agent runs in now; Gone says why restart t no longer belongs to it, "" while it
	// does (code: a ModeRestartReason…). sure asks its terminal host too.
	Process(ctx context.Context, id string) Process
	Gone(ctx context.Context, id string, t RestartTicket, sure bool) (why, code string, err error)
	// Allowed refuses a session that may not run in another mode; SignedIn one whose launcher's sign-in is gone.
	Allowed(id string) error
	SignedIn(ctx context.Context, id, own string) error
	// These put the restart off (ErrRestartLater): AtRest while the agent works or waits for the user (with pane, as its
	// host shows it there now), BoxFree while its input box holds something, BeforeKeys, asked ahead of each key, while the
	// screen would take the key for something else.
	AtRest(ctx context.Context, id, pane string) error
	BoxFree(ctx context.Context, id, pane string) error
	BeforeKeys(ctx context.Context, id, pane string) error
	// Report tells the manager what became of session id's restart in mode.
	Report(id, mode, outcome, reason string)
}

// Restarts are the sessions that wait to start again in another mode.
func (b *Book) Restarts() *Restarts { return &b.restarts }

// restarter is the one CLI whose agents start again for a mode.
func (f Flow) restarter() Restarter { return f.sessions.CLI("").restart }

// Restartable says why session id cannot be started again in its terminal, nil when it can: an agent in a pane of a host
// that can start one there, on a launcher Persona can tell, in a folder Persona can tell.
func (f Flow) Restartable(ctx context.Context, id string) error {
	_, _, err := f.restartPlace(ctx, id)
	return err
}

func (f Flow) restartPlace(ctx context.Context, id string) (own string, p *launcherPlan, err error) {
	site, err := f.Site(ctx, id, false, SwitchUnsupported)
	if err != nil {
		return "", nil, err
	}
	p = &launcherPlan{site: site, cli: f.sessions.CLI(site.agent.Agent)}
	own, known := p.cli.source.Own(id)
	if p.cwd = p.cli.source.Folder(id, site.agent); !known || p.cwd == "" {
		return "", nil, SwitchUnsupported("Persona cannot tell the launcher or the folder to resume it with")
	}
	return own, p, nil
}

// QueueRestart queues session id's restart in mode for the process it runs in now, and has it tried at once (it waits
// when the agent is busy). Where that process or its launcher cannot be told, unknown is returned and nothing is queued.
func (f Flow) QueueRestart(ctx context.Context, id, mode string, unknown error) error {
	r := f.restarter()
	proc := r.Process(ctx, id)
	if !proc.Known() {
		f.log("session %s: restart in permission mode %s refused: its process is not known", id, mode)
		return unknown
	}
	// The sign-in gate of the start, here before the restart is queued and before anything is quit, so a signed-out profile
	// answers the pick with its guidance instead of queueing a restart whose later failure would carry an empty reason.
	own, known := f.Own(id)
	if !known {
		f.log("session %s: restart in permission mode %s refused: its launcher is not known", id, mode)
		return unknown
	}
	if err := r.SignedIn(ctx, id, own); err != nil {
		return err
	}
	f.edits.DropPermission(id, mode)
	f.book.restarts.Set(id, mode, time.Now(), proc)
	f.log("session %s: restart in permission mode %s waits for the agent's turn to end (pid %d, pane %s pid %d)", id, mode, proc.PID(), proc.Pane(), proc.PanePID())
	f.conn.NotifySessions()
	go f.TryRestart(id)
	return nil
}

// CallOffRestart drops a restart session id waits for, as a pick of another mode, picked, does, and reports whether one
// was dropped. A pick of the mode the session runs in now calls it off and changes nothing else (#11089); any other
// replaces it.
func (f Flow) CallOffRestart(id, picked, runsIn string) bool {
	mode := f.book.restarts.Ticket(id).Mode()
	if mode == "" {
		return false
	}
	reason := proto.ModeRestartReasonReplaced
	if runsIn == picked {
		reason = proto.ModeRestartReasonCancelled
	}
	f.book.restarts.Drop(id)
	f.log("session %s: waiting restart in permission mode %s dropped: %s picked (%s)", id, mode, picked, reason)
	f.restarter().Report(id, mode, proto.ModeRestartDropped, reason)
	f.conn.NotifySessions()
	return true
}

// RestartRow marks a row whose agent waits for a restart, and starts it once the row is idle.
func (f Flow) RestartRow(s *proto.Session) {
	t := f.book.restarts.Ticket(s.SessionID)
	mode := t.Mode()
	if mode == "" {
		return
	}
	if s.PermissionMode == mode && s.BypassAvailable && !t.Applying() {
		f.book.restarts.Drop(s.SessionID) // in it already (set at the computer)
		f.restarter().Report(s.SessionID, mode, proto.ModeRestartDone, proto.ModeRestartReasonAlreadyIn)
		return
	}
	// One being carried out is left alone: quitting that process is the restart's own first step.
	if !t.Applying() && f.dropGone(s.SessionID, t) {
		go f.conn.NotifySessions()
		return
	}
	s.BypassPending = mode == proto.ModeBypass
	if s.PaneID != "" && !s.Starting && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) {
		go f.TryRestart(s.SessionID)
	}
}

// dropGone drops session id's waiting restart t when the process it was picked for is gone (#10296).
func (f Flow) dropGone(id string, t RestartTicket) bool {
	why, code, _ := f.restarter().Gone(context.Background(), id, t, false)
	if why == "" {
		return false
	}
	f.book.restarts.Drop(id)
	f.restarter().Report(id, t.Mode(), proto.ModeRestartDropped, code)
	f.log("session %s: waiting restart in another permission mode dropped: %s", id, why)
	return true
}

// TryRestart tries session id's queued restart, when one is due, and settles it.
func (f Flow) TryRestart(id string) {
	r, waiting := f.restarter(), &f.book.restarts
	if expired := waiting.Expire(id, time.Now(), RestartMaxAge); expired != "" {
		f.log("session %s: restart in permission mode %s dropped: picked over %v ago", id, expired, RestartMaxAge)
		r.Report(id, expired, proto.ModeRestartDropped, proto.ModeRestartReasonExpired)
		f.conn.NotifySessions()
		return
	}
	mode := waiting.Take(id, time.Now(), RestartMaxAge)
	if mode == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ProbeWait)
	defer cancel()
	err := f.runRestart(ctx, r, id, mode)
	if !waiting.Settle(id, mode, err, time.Now()) {
		return
	}
	if outcome, reason := RestartOutcome(err); outcome != "" {
		if err == nil {
			f.log("session %s: restarted in permission mode %s", id, mode)
		} else {
			f.log("session %s: restart in permission mode %s dropped: %v", id, mode, err)
		}
		r.Report(id, mode, outcome, reason)
	}
	f.conn.NotifySessions()
}

// runRestart restarts session id in mode when its turn is over, holding the input as a message does.
func (f Flow) runRestart(ctx context.Context, r Restarter, id, mode string) error {
	release, err := r.Turn(ctx, id)
	if err != nil {
		return ErrRestartLater
	}
	defer release()
	if f.book.restarts.Ticket(id).Mode() != mode {
		return nil // dropped while it waited for the input
	}
	if err := f.stillItsProcess(ctx, r, id); err != nil {
		return err // a later process is never restarted by it (#10296)
	}
	if err := r.Allowed(id); err != nil {
		return err
	}
	if err := r.AtRest(ctx, id, ""); err != nil {
		return err
	}
	site, err := f.Site(ctx, id, false, SwitchUnsupported)
	if err != nil {
		return err
	}
	pane := site.agent.PaneID
	// Drain picks against the original, verified process. Resuming consumes the confirmed settings; never retarget a stale
	// pick to a different process.
	if f.modelWaits(id) {
		_ = f.edits.ApplyQueuedModelLocked(ctx, id)
		if f.modelWaits(id) {
			return ErrRestartLater
		}
	}
	defer f.edits.InputTurn(id)()
	f.edits.ApplyTerminalEffort(ctx, id)
	if f.edits.EffortWaits(id) {
		return ErrRestartLater
	}
	if err := r.AtRest(ctx, id, pane); err != nil {
		return err
	}
	if err := f.stillItsProcess(ctx, r, id); err != nil {
		return err
	}
	if err := r.BoxFree(ctx, id, pane); err != nil {
		return err
	}
	if err := r.BeforeKeys(ctx, id, pane); err != nil {
		return err
	}
	return f.restartIn(ctx, r, id, mode)
}

func (f Flow) modelWaits(id string) bool {
	q := f.QueuedModel(id)
	return q != nil && q.Error == ""
}

func (f Flow) stillItsProcess(ctx context.Context, r Restarter, id string) error {
	why, code, err := r.Gone(ctx, id, f.book.restarts.Ticket(id), true)
	if err != nil || why == "" {
		return err
	}
	return NewRestartGoneError(why, code)
}

// restartIn quits session id's agent and resumes it in the same terminal, on its own launcher and model, in mode. A start
// that does not come up is followed by one in the mode it had, as a failed launcher switch comes back.
func (f Flow) restartIn(ctx context.Context, r Restarter, id, mode string) error {
	defer f.book.Mark(id)()
	own, plan, err := f.restartPlace(ctx, id)
	if err != nil {
		return err
	}
	prev, had := f.records.Get(id)
	source := plan.cli.source
	ran := source.RanWith(id, prev)
	// The last look before the first Ctrl+C.
	if why := source.Busy(ctx, id); why != "" {
		return ErrRestartLater
	}
	// The sign-in gate of the start again, before the quit: a signed-out profile leaves the running session untouched
	// instead of ending it and then refusing the resume.
	if err := r.SignedIn(ctx, id, own); err != nil {
		return err
	}
	row := starting(id, plan.cwd, own, plan.cli.name, plan.site.agent.WorkspaceID, had, nil)
	row.PermissionMode, row.BypassPending = ran.mode, true
	release, ok := f.occupy(id, row, Connection.NotifySessions)
	if !ok {
		return SwitchUnderWay()
	}
	defer release()
	// From the first Ctrl+C on, on its own clock: the agent is never left half restarted.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Budget)
	defer cancel()
	pane := plan.site.agent.PaneID
	f.log("session %s: restarting in %s on launcher %s in %s", id, mode, own, pane)
	if _, err := f.replace(wctx, replacement{id: id, own: own, to: own, cwd: plan.cwd, site: plan.site, cli: plan.cli,
		forward: NewRan(mode, ran.effort, ran.launch, ran.back), back: ran, prev: prev, had: had,
		before: func() error { return r.BeforeKeys(wctx, id, pane) },
		target: "in " + mode, home: "as before", stays: "on as before", returned: "it runs as before"}); err != nil {
		return err
	}
	f.conn.NoteModes(id, mode, "")
	return nil
}
