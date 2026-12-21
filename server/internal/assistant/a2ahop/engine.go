package a2ahop

import (
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// Engine is the stateful A2A delivery, confirmation-window, retry and in-session
// routing component. It owns the wake signal channel and shares the canonical
// wake and in-turn books with the root Service through pointers, so there is a
// single writer for each book. All external capability reaches it through Deps.
type Engine struct {
	d Deps

	// a2aWake is the non-blocking kick channel for the delivery loop.
	a2aWake chan struct{}

	// a2aWakes is the coalesce/rate/failure book shared with the root Service.
	a2aWakes *a2aWakeBook

	// a2aInTurn is the in-turn report/card/conv book shared with the root Service.
	a2aInTurn *inturn.Book[inTurnNote]
}

// New builds the A2A hop engine over the root-supplied dependency port and the
// two shared books. The books are owned by the root Service and passed by
// pointer so white-box callers and the engine observe the same state.
func New(d Deps, wakes *a2aWakeBook, inTurn *inturn.Book[inTurnNote]) *Engine {
	return &Engine{
		d:         d,
		a2aWake:   make(chan struct{}, 1),
		a2aWakes:  wakes,
		a2aInTurn: inTurn,
	}
}

// Exported aliases let the root package and its white-box tests name the
// engine's record types without crossing the package boundary into fields.
type (
	Ref             = a2aRef
	Event           = a2aEvent
	Task            = a2aTask
	Body            = a2aBody
	Launch          = a2aLaunch
	Caller          = a2aCaller
	Note            = inTurnNote
	WakeBook        = a2aWakeBook
	Store           = a2aStore
	WakeInTurnClaim = wakeInTurnClaim
	ClaimedWakeCard = claimedWakeCard
	SendMeta        = a2aSendMeta
	SendOpts        = a2aSendOpts
)

// mcpWaitNotifier is the device notifier the in-turn signal path probes. It is
// structurally identical to the root mcpWaitNotifier.
type mcpWaitNotifier interface {
	Notify(devicewire.NodeEvent)
}

// systemEvent is the engine-side projection of a budgeted system event. Its
// fields stay unexported because the construction site is inside this package;
// the Deps adapter maps them to the root event record.
type systemEvent struct {
	budget       int
	key          string
	title        string
	source       string
	status       string
	link         string
	payload      string
	excerpt      string
	excerptBytes int
}

// launchCustodyMeta is the custody label passed to a resolved start.
type launchCustodyMeta = CustodyMeta

// a2aTaskView is the wire projection returned to collab dispatch readers.
type a2aTaskView = TaskView
