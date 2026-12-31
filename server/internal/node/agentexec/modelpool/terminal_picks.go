package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TerminalPicks are the choices made for running terminal agents that wait to
// be typed. They live as long as the resident process. The lock protects only
// snapshots; a write reservation and the input queue serialize the actual input.
type TerminalPicks struct {
	input       keyqueue.Queue
	mu          sync.Mutex
	queued      map[string]*recordwire.QueuedModel // model picks of sessions without a state record
	retries     map[string]queuedRetry
	permissions map[string]terminalPermission
	efforts     map[string]effortChange
	confirmed   map[string]terminalEffort
	left        map[string]*leftMode // by pane
}

// TerminalPort supplies the process, input and storage effects for one node
// connection. No connection or callback is retained in the resident book.
type TerminalPort interface {
	terminalHost
	terminalModes
	terminalInput
	terminalEffortDriver
	terminalQueue
}

type terminalHost interface {
	Agent(string) (host.Agent, bool)
	AgentProcess(string) (int, string)
	ProcessAlive(int, string) bool
	ProcessUnknownError() error
	ProbeWait() time.Duration
	ReadPane(context.Context, string, string, int) (string, error)
	PaneHost(string) (host.Host, host.PaneRef, error)
	RefreshHost(context.Context, host.Host) error
	Logf(string, ...any)
}

type terminalModes interface {
	ReportModeRestart(id, mode, outcome, reason string)
	IsGuest(string) bool
	IsDispatchReadonly(string) bool
	Refuse(string, string, json.RawMessage) error
	RefuseI18n(context.Context, string, string, json.RawMessage) error
	NoPaneForModes(string) error
	NoteModes(id, mode, effort string)
	ModesOf(string) (string, string)
	DriveModes(string) func()
	TuiSetMode(context.Context, string, string, string) (bool, error)
	PreservePlanThen(id, prevMode, newMode string)
	FollowResumeMode(id, mode string)
	ValidModes(mode, effort string) error
}

type terminalInput interface {
	TerminalInputHeld(text string) bool
	ModelQueuePane(id, pane, agent string) bool
	AgentsListRefusal(string) error
	AwaitingInput(string) bool
	DialogRefusal(string) error
	PaneGone(error) bool
	Finished(error) bool
	UnreadBox() error
	TryWrite(string) (func(), bool)
	Driving(string) bool
	NeedsRestart(id, mode string) bool
	NotifySoon()
	NotifyEffortChange()
	HookProcess(string) (int, string)
	ValidateRoute(context.Context, string, string) error
}

type terminalEffortDriver interface {
	Launcher(string) string
	CurrentModel(id string) (launcher, model string)
	ResolveModel(context.Context, string, string) (string, error)
	LiveProcess(context.Context, string) (int, string)
	ModelArg(launcher, model string) string
	ManagedLauncher(string) (proto.ManagedLauncher, bool)
	CachedModels(string) (proto.LauncherModels, bool)
	ProcessEffort(int) string
	CheckEffortPane(context.Context, string) error
	StrayPicker(context.Context, string) (bool, error)
	PaneDialogRefusal(context.Context, string) error
	DriveEffort(context.Context, string, string, string) error
	ConfirmModelEffort(id, effort string)
}

type terminalQueue interface {
	ApplyModel(context.Context, string, string, string, *recordwire.QueuedModel) (bool, string, error)
}

// Switches is what the agent waits with besides: being started again, and the switch a model pick takes the place of.
type Switches interface {
	// InFlight: it is being started again. UnderWay: that, or its checks run, or it starts by itself; Refusal refuses a
	// change meanwhile.
	InFlight(id string) bool
	UnderWay(id string) bool
	Refusal(id string) error
	QueuedModel(id string) *recordwire.QueuedModel
	QueueModel(id string, q *recordwire.QueuedModel)
}

// TerminalEdits coordinates the session's three interdependent choices.
type TerminalEdits struct {
	port     TerminalPort
	switches Switches
	picks    *TerminalPicks
	maxAge   time.Duration
}

func NewTerminalEdits(port TerminalPort, switches Switches, picks *TerminalPicks, maxAge time.Duration) TerminalEdits {
	return TerminalEdits{port, switches, picks, maxAge}
}

// InputTurn takes session id's turn at its terminal's settings.
func (n TerminalEdits) InputTurn(id string) (release func()) { return n.picks.input.Take(id) }

// EffortWaits says that an effort picked for session id is not typed yet.
func (n TerminalEdits) EffortWaits(id string) bool {
	c := n.picks.EffortChange(id)
	return c.target != "" && !c.failed
}

func editErrorCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// A delayed permission pick is not a grant. Like a bypass restart it belongs
// only to this live terminal, never to another process that resumes the id.
type terminalPermission struct {
	mode, pane string
	pid        int
	start      string
	at         time.Time
	failed     bool
}

func (s *TerminalPicks) Permission(id string) terminalPermission {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.permissions[id]
}

func (s *TerminalPicks) setPermission(id string, pick terminalPermission) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pick.mode == "" {
		delete(s.permissions, id)
		return
	}
	if s.permissions == nil {
		s.permissions = make(map[string]terminalPermission)
	}
	s.permissions[id] = pick
}

// ModeSite is where a mode is pressed: one run of a session in one pane, on one connection to the manager. Two of them
// are equal only for the same run on the same connection.
type ModeSite struct {
	id, pane    string
	connection  uint64
	launch      record.PaneRun // the launch this node confirmed, the zero one when it confirmed none
	started     int64
	incarnation string
	pid         int
	process     string
}

// NewModeSite names the run of session id in pane: what its record says of the start, and the process its hooks name.
func NewModeSite(id, pane string, connection uint64, launch record.PaneRun, started time.Time, incarnation string, pid int, process string) ModeSite {
	return ModeSite{id, pane, connection, launch, started.UnixNano(), incarnation, pid, process}
}

// leftMode is one change of mode that failed after a key, and the mode the terminal showed last. Each failure is one of
// its own, also when it shows what the one before it did.
type leftMode struct {
	site  ModeSite
	shown string
}

// FinishDrive records how a change of mode at site ended. One that pressed nothing says nothing about the failure before
// it.
func (s *TerminalPicks) FinishDrive(site ModeSite, shown string, changed bool, err error) {
	if !changed {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.left, site.pane)
		return
	}
	if s.left == nil {
		s.left = make(map[string]*leftMode)
	}
	s.left[site.pane] = &leftMode{site: site, shown: shown}
}

// ModeRead is a read of a pane that began after the failure it can settle. The zero ModeRead settles none.
type ModeRead struct{ failure *leftMode }

// BeforeRead is taken before pane is read, for only a screen read after a change failed says where it left the terminal.
func (s *TerminalPicks) BeforeRead(pane string) ModeRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ModeRead{s.left[pane]}
}

// Correction is the session whose mode text corrects, and that mode: "" for a screen that settles nothing.
func (r ModeRead) Correction(text string) (id, mode string) {
	if r.failure == nil {
		return "", ""
	}
	if mode = TuiMode(text); mode == "" || mode == r.failure.shown {
		return "", ""
	}
	return r.failure.site.id, mode
}

// Consume settles the failure r was taken after, if it still stands and now is the run it happened in.
func (s *TerminalPicks) Consume(r ModeRead, now ModeSite) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.failure == nil || r.failure.site != now || s.left[now.pane] != r.failure {
		return false
	}
	delete(s.left, now.pane)
	return true
}

// effortChange keeps a busy Claude Code's requested effort separate from its confirmed effort.
// Clients that can retain a refused send can wait for the confirmed choice.
type effortChange struct {
	target string
	pane   string
	failed bool
	pid    int
	start  string
}

type terminalEffort struct {
	pane  string
	value string
	at    time.Time
}

func (s *TerminalPicks) EffortChange(id string) effortChange {
	change, _ := s.terminalEfforts(id)
	return change
}

func (s *TerminalPicks) terminalEfforts(id string) (effortChange, terminalEffort) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.efforts[id], s.confirmed[id]
}

func (s *TerminalPicks) SetEffortChange(id string, change effortChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if change.target == "" {
		delete(s.efforts, id)
		return
	}
	if s.efforts == nil {
		s.efforts = make(map[string]effortChange)
	}
	s.efforts[id] = change
}

// The confirming picker can finish on a disconnected Node. Store its result and lift the barrier together so
// every subsequent connection can list the confirmed value, even if no Node was serving when the picker finished.
func (s *TerminalPicks) confirmTerminalEffort(id, pane, effort string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.confirmed == nil {
		s.confirmed = make(map[string]terminalEffort)
	}
	s.confirmed[id] = terminalEffort{pane: pane, value: effort, at: time.Now()}
	delete(s.efforts, id)
}

func (p terminalPermission) Mode() string { return p.mode }
func (p terminalPermission) Failed() bool { return p.failed }
func (c effortChange) Target() string     { return c.target }
func (c effortChange) Failed() bool       { return c.failed }
func NewEffortChange(target, pane string, failed bool) effortChange {
	return effortChange{target: target, pane: pane, failed: failed}
}

// EffortSnapshot returns the effective level only for the confirming pane.
func (s *TerminalPicks) EffortSnapshot(id, pane string) (string, time.Time) {
	_, confirmed := s.terminalEfforts(id)
	if confirmed.pane != pane {
		return "", time.Time{}
	}
	return confirmed.value, confirmed.at
}

// ProjectEffort reads pending and confirmed levels in the same critical section.
func (s *TerminalPicks) ProjectEffort(row *proto.Session) (string, time.Time) {
	change, confirmed := s.terminalEfforts(row.SessionID)
	if change.target != "" {
		row.PendingEffort = &change.target
		row.EffortChangeFailed = change.failed
	}
	if row.Agent != "claude" || row.PaneID != confirmed.pane {
		return "", time.Time{}
	}
	return confirmed.value, confirmed.at
}
