package switchflow

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Time: the checks before the quit take at most ProbeWait; from the first Ctrl+C on, everything runs on its own clock
// (the caller going away does not leave the agent half switched), at most Budget: the quit (about 8 s), the shell coming
// back (exitWait), the start (startWait), and after a failed one the pane cleared again and the agent brought back (the
// same bounds). The hub waits switchSendWait for a message with apply_switch (hub/send.go), longer than both together.
const (
	// MaxAge is how long a pick waits: a message that comes later drops it.
	MaxAge    = 24 * time.Hour
	ProbeWait = time.Minute
	Budget    = 5 * time.Minute
	exitWait  = 10 * time.Second
	startWait = 90 * time.Second
	// acrossBudget bounds a switch to another CLI: up to three starts where the launcher switch has two (the earlier
	// session, a fresh one, the agent back on its own launcher).
	acrossBudget = Budget + 30*time.Second
)

// Site is the verified terminal pane an agent is replaced in: the agent, its host and its pane.
type Site struct {
	agent host.Agent
	host  host.Host
	ref   host.PaneRef
}

// NewSite is a's pane ref on h.
func NewSite(a host.Agent, h host.Host, ref host.PaneRef) Site {
	return Site{agent: a, host: h, ref: ref}
}

func (s Site) Agent() host.Agent { return s.agent }
func (s Site) Host() host.Host   { return s.host }
func (s Site) Ref() host.PaneRef { return s.ref }

// Sessions says of a session what other owners decide: where it runs, which CLI answers for it, whether its start runs.
type Sessions interface {
	Held(id string) Held
	// Site is the pane session id's agent runs in, on a host that starts agents there itself.
	Site(ctx context.Context, id string) (Site, error)
	// CLI is what agent's CLI answers for a switch.
	CLI(agent string) CLI
	// LauncherCLI is the CLI launcher starts in a terminal.
	LauncherCLI(ctx context.Context, launcher string) (string, error)
	Starting(id string) bool
	// LauncherModel is the model launcher names for itself, "" when it names none.
	LauncherModel(launcher string) string
	// Handoff tells CLI to of the conversation that ran in legs and now runs in session id of from: all of it, or, for
	// after at or above 0, only what came after leg after, the last that to remembers.
	Handoff(legs []proto.EngineLeg, after int, id, from, to string) (string, error)
	// StartMode is the permission mode the gates let CLI to start in for a session that ran in mode, "" for its launcher's
	// own. A read-only session starts in one that keeps it so.
	StartMode(to, mode string, readonly bool) string
	// FirstMessage is text, the user's message, behind h as the agent takes it.
	FirstMessage(h *recordwire.Handoff, text string) string
}

// Terminals acts on the terminals of this computer.
type Terminals interface {
	Refresh(ctx context.Context)
	// Front is the pane session id's agent runs in, rid of what only the launcher it leaves asks there.
	Front(ctx context.Context, id string) (pane string, err error)
	// Dir is the directory pane works in, "" when its host does not say.
	Dir(ctx context.Context, pane string) string
	// Quit has session id's agent leave pane; before runs ahead of each key and can call it off.
	Quit(ctx context.Context, id, pane string, before func() error) (bool, error)
	// Ready refuses a pane whose input box cannot take a message for agent: a draft, a dialog. again is the last look
	// before the quit, which closes and clears nothing for the sender.
	Ready(ctx context.Context, pane, agent string, again bool) error
	// StartAt has the start under ctx open in site, with shells in front of it.
	StartAt(ctx context.Context, site Site, shells []string) context.Context
	// MoveTab marks site's tab as session to's when it was marked as from's.
	MoveTab(ctx context.Context, site Site, from, to string)
}

// CLI is what one CLI answers for a switch, each part nil when it has no such answer.
type CLI struct {
	name     string
	title    string
	source   Source
	target   Target
	relaunch Relauncher
	restart  Restarter
}

// NewCLI is the CLI called name, title to a person, with the answers it has.
func NewCLI(name, title string, source Source, target Target, relaunch Relauncher, restart Restarter) CLI {
	return CLI{name: name, title: title, source: source, target: target, relaunch: relaunch, restart: restart}
}

// Name is the CLI a live agent of it is switched from, "" for one no Source answers for.
func (c CLI) Name() string {
	if c.source == nil {
		return ""
	}
	return c.name
}

// Source is the CLI a session leaves: what it answers about leaving its terminal and coming back.
type Source interface {
	// Own is the launcher session id runs on, and whether that is known; VerifyOwn says why it cannot bring it back.
	Own(id string) (launcher string, known bool)
	VerifyOwn(ctx context.Context, own string) error
	// Busy says why a switch waits for a later message, StillOpen why the conversation is still open after the quit. By
	// then the pane names no agent, so that one is asked of the stretch Departure named before it.
	Busy(ctx context.Context, id string) string
	StillOpen(leg string) error
	// Folder is the directory the conversation of session id, in agent a, belongs to.
	Folder(id string, a host.Agent) string
	// CheckBack and RanWith are what coming back takes: whether its launcher still can, and how the agent ran.
	CheckBack(ctx context.Context, id, own string) error
	RanWith(id string, prev record.View) Ran
	// Departure is the id of the stretch the session leaves in the conversation's history, and the CLI's own id of that
	// conversation when it is not the session's.
	Departure(id, pane string) (leg, native string)
	ComeBack(ctx context.Context, m *Move) error
	Left(m *Move)
}

// Target is the CLI a switch moves to: its launcher, its model, the earlier session it can resume and the start.
type Target interface {
	CheckEffort(effort string) error
	CheckLauncher(ctx context.Context, launcher, model string) error
	// Fresh is the model and effort a fresh session of it runs with for ps, "" for the launcher's own.
	Fresh(ctx context.Context, ps proto.PendingSwitch) (model, effort string, err error)
	// Parked says whether earlier session id can be resumed: its directory, its model, and why not ("" when it can).
	Parked(ctx context.Context, p *Plan, id string) (cwd, model, why string)
	// RecordIn is the record a start in pane writes, of earlier session parked or of a fresh one (""): "" when only the
	// start names it.
	RecordIn(pane, parked string) string
	// StartLeg starts the new session in the switch's pane (ctx) and returns its id, also with an error when it may have
	// the message.
	StartLeg(ctx context.Context, m *Move, h *recordwire.Handoff, cwd, prompt string) (string, error)
	// Unseen follows a start that may have prompt but named no session.
	Unseen(m *Move, prompt string)
	// RecordedAs is what the switch gives the record of its session: the model and effort where it has none, the mode where
	// Persona had no record of it.
	RecordedAs(m *Move) (model, effort, mode string)
	AcceptedModel(m *Move, newID string)
}

// Relauncher is a CLI whose terminal agent can start again in its pane with its conversation, on a launcher of its own.
type Relauncher interface {
	// Off says that session id's agent does not run on the launcher its record names.
	Off(id string) bool
	// PlanLauncher works out the conversation's directory and what the agent runs with on the launcher of ps.
	PlanLauncher(ctx context.Context, id string, site Site, ps proto.PendingSwitch) (cwd string, forward Relaunch, err error)
	// PlanStopped is the model session id, not running, resumes with on launcher (model, else the launcher's default).
	PlanStopped(ctx context.Context, id, launcher, model string) (string, error)
	// Relaunch starts session id's conversation again in the pane of ctx, and returns that pane.
	Relaunch(ctx context.Context, id, launcher, cwd, workspace string, as Ran) (pane string, err error)
}

// Relaunch is how a CLI starts an agent of its own again. Only that CLI reads more of it than the model's name, "" for the
// launcher's own.
type Relaunch interface{ ModelName() string }

// Ran is how an agent runs, or ran: its permission mode, its effort and its model. The zero Ran says nothing of any.
type Ran struct {
	mode, effort string
	launch       Relaunch
	back         string // the mode it comes back in
}

// NewRan is an agent in mode with effort, as launch says; back is the mode it comes back in, "" to leave that to its record.
func NewRan(mode, effort string, launch Relaunch, back string) Ran {
	return Ran{mode: mode, effort: effort, launch: launch, back: back}
}

func (r Ran) Mode() string     { return r.mode }
func (r Ran) BackMode() string { return r.back }
func (r Ran) Effort() string   { return r.effort }
func (r Ran) Launch() Relaunch { return r.launch }

// Choices are the model picks that wait for a session with no record.
type Choices interface {
	Queued(id string) *recordwire.QueuedModel
	Queue(id string, q *recordwire.QueuedModel)
	DropQueued(id string)
}

// Edits types what waits for an agent into its terminal before the agent starts again.
type Edits interface {
	// InputTurn takes session id's turn at its terminal's settings.
	InputTurn(id string) (release func())
	ApplyQueuedModelLocked(ctx context.Context, id string) error
	ApplyTerminalEffort(ctx context.Context, id string)
	EffortWaits(id string) bool
	// DropPermission forgets a mode that waits to be typed, as mode, picked now, takes its place.
	DropPermission(id, mode string) bool
}

// Flow carries out the switches of one hub connection. It holds nothing of its own.
type Flow struct {
	book      *Book
	edits     Edits
	picks     Choices
	records   *record.Store
	panes     *panes.PaneBook
	turns     *sessionexec.Directory
	sessions  Sessions
	terminals Terminals
	conn      Connection
	quitWait  time.Duration
	log       func(format string, args ...any)
}

// New is the Flow of connection conn over the resident books. quitWait is how long an agent has to leave after Ctrl+C.
func New(book *Book, picks Choices, records *record.Store, bound *panes.PaneBook, turns *sessionexec.Directory, sessions Sessions,
	terminals Terminals, conn Connection, quitWait time.Duration, log func(string, ...any)) Flow {
	return Flow{book: book, picks: picks, records: records, panes: bound, turns: turns, sessions: sessions, terminals: terminals, conn: conn, quitWait: quitWait, log: log}
}

// WithEdits is f for an agent whose settings edits types. Those ask f what the agent waits with besides.
func (f Flow) WithEdits(edits Edits) Flow {
	f.edits = edits
	return f
}

// InFlight: session id's agent has been quit and is being started again.
func (f Flow) InFlight(id string) bool { return f.book.InFlight(id) }

// Pending is the switch session id waits with, nil when none: its record's, else the book's.
func (f Flow) Pending(id string) *proto.PendingSwitch {
	if st, ok := f.records.Get(id); ok && st.PendingSwitch() != nil {
		ps := *st.PendingSwitch()
		return &ps
	}
	return f.book.Unrecorded(id)
}

// Shown is the switch row s shows as waiting or under way, nil when none. st is the session's record, when it has one
// (recorded). A switch under way is shown as old as it is until it ends, and so is one whose new session is looked for
// late: a launcher of its own CLI picked meanwhile does not hide it. One that waits is not shown past MaxAge: the next
// message that would carry it out drops it.
func (f Flow) Shown(s *proto.Session, st record.View, recorded bool) *proto.PendingSwitch {
	ps := s.PendingSwitchValue()
	if s.Starting && ps != nil { // its own row (Book.Listed)
		return ps
	}
	if recorded {
		ps = st.PendingSwitch()
	}
	if ps == nil {
		ps = f.book.Unrecorded(s.SessionID)
	}
	if late := f.book.Late(s.SessionID); late != nil {
		if ps == nil || ps.Agent == "" {
			ps = late
		}
		return ps
	}
	if ps != nil && !f.book.Busy(s.SessionID) && time.Since(ps.At) > MaxAge {
		return nil
	}
	return ps
}

// Waits is what row s shows its session to wait with, nil for neither: a switch (Shown), else a model pick no older than
// MaxAge. One takes the other's place in one write of the record, so both are read from st when there is one. Without a
// record they are in two books, the new choice written before the old one goes: when neither is there the switch is
// looked for once more.
func (f Flow) Waits(s *proto.Session, st record.View, recorded bool) (*proto.PendingSwitch, *proto.QueuedModel) {
	if ps := f.Shown(s, st, recorded); ps != nil {
		return ps, nil
	}
	q := st.PendingModel()
	if !recorded || q == nil {
		q = f.picks.Queued(s.SessionID)
	}
	if q == nil {
		return f.Shown(s, st, recorded), nil
	}
	if time.Since(q.At) > MaxAge {
		return nil, nil
	}
	return nil, &q.QueuedModel
}

// put sets session id's pending switch (nil: none) where it is kept, in place of a model pick that waits, and tells the
// hub.
func (f Flow) put(id string, ps *proto.PendingSwitch) {
	f.set(id, ps)
	f.conn.NotifySessions()
}

func (f Flow) set(id string, ps *proto.PendingSwitch) {
	if f.records.QueueLauncher(id, ps) {
		f.book.setPending(id, nil)
	} else {
		f.book.setPending(id, ps)
	}
	if ps != nil {
		f.picks.DropQueued(id)
	}
}

// UnderWay: session id's agent is being started again right now, by a message carrying out a switch (from its checks on,
// on this connection or the last one's) or a start listed as starting: a pick or a stop is refused rather than held for
// it.
func (f Flow) UnderWay(id string) bool { return f.book.Busy(id) || f.sessions.Starting(id) }

// Starting: session id's agent is being started, by itself or by a switch past its checks.
func (f Flow) Starting(id string) bool { return f.sessions.Starting(id) || f.book.InFlight(id) }

// Refusal refuses what would type into session id's pane or press its keys while a switch of it is carried out, maybe
// on the last connection, whose typing lock this one's does not hold. nil when none is.
func (f Flow) Refusal(id string) error {
	if !f.book.Busy(id) {
		return nil
	}
	return SwitchUnderWay()
}

// Resume is the user's Resume of session id taking its turn: once no switch quits it, starts it again or holds it, it is
// registered as resuming it until done is called, so a switch to another CLI does not resume the same session beside it
// (Book.hold). After the wait the Resume finds the agent running, or resumes it as it is then. started waits for a start
// of the session in the background. ctx ending gives up the wait, not the Resume.
func (f Flow) Resume(ctx context.Context, id string, started func(context.Context, string) error) (done func()) {
	for {
		_ = started(ctx, id)
		_ = f.book.Wait(ctx, id)
		f.turns.Writes().Take(id)() // the message's turn, whose switch registers only once it is under way
		if done, ok := f.book.Resuming(id); ok || ctx.Err() != nil {
			if !ok {
				return func() {}
			}
			return done
		}
	}
}

// Occupy registers the replacement of session id's agent as under way, listed as row meanwhile, for one at a time. release
// ends it and has the connection serving by then, whose list shows the row on its launcher again, and this one list it
// soon. ok is false while another one is under way.
func (f Flow) Occupy(id string, row proto.Session) (release func(), ok bool) {
	return f.occupy(id, row, func(c Connection) { c.NotifySessionsSoon() })
}

func (f Flow) occupy(id string, row proto.Session, tell func(Connection)) (release func(), ok bool) {
	if !f.book.begin(id, row) {
		return nil, false
	}
	return func() {
		f.book.end(id)
		f.eachConnection(tell)
	}, true
}

// eachConnection has tell for the connection serving now, when that is another one, and for this one.
func (f Flow) eachConnection(tell func(Connection)) {
	if serving := f.book.Serving(); serving != nil && serving != f.conn {
		tell(serving)
	}
	tell(f.conn)
}

// starting is the row listed of session id while its agent is replaced in site.
func starting(id, cwd, launcher, agent, workspace string, recorded bool, ps *proto.PendingSwitch) proto.Session {
	s := proto.Session{SessionID: id, Cwd: cwd, Launcher: launcher, Agent: agent, Status: proto.StatusIdle, Starting: true,
		StartedByPersona: recorded, UpdatedAt: time.Now().UTC(), WorkspaceID: workspace}
	if ps != nil {
		s.SessionPending = &proto.SessionPending{PendingSwitch: ps}
	}
	return s
}

// refuse is a coded refusal of a switch: nothing of a message was typed.
func refuse(code, format string, args ...any) error {
	data, _ := json.Marshal(map[string]string{"delivered": sessionexec.DeliveredNone})
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...), Data: data}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
