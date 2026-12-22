// Package kbhistory drives resumable, paced archive reads. The host supplies
// connector access, consent decisions and storage for approved assets.
//
//persona:layer application
package kbhistory

import (
	"context"
	"encoding/json"
	mrand "math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// The history import (docs/assistant/knowledge.md "History import"): a chat connector that can read its
// conversations backwards (connectors.history_chats / history / history_anchors, read-only) hands their older
// messages to the knowledge base, which merges them into the day files as archive only.
//
// The host schedules the import independently of its knowledge base loop. Progress lives on disk under history/
// (files.go), so a redeploy at any time loses nothing: a restart goes on from each chat's state. It reads
// a source only when all of these hold: the knowledge base is on and writable, kb.history.enabled is true and lists
// the source, the owner approved the source's plan in the assistant chat (kb_history_resume), there is no STOP, and
// the source does not wait for the search index (Indexed). One source at a time, in the order kb.history
// lists them; one request in flight, ever; every wait drawn afresh (pace.go). A call that timed out or an
// answer it does not know stops the whole import (STOP, a push) until a person looks; nothing is retried by itself.
// A stop never cancels the call in flight: it takes effect before the next one.

const (
	CallTimeout          = 3 * time.Minute // one call (the hub bounds it at two)
	historyWaitStep      = 30 * time.Second
	historyPauseMost     = 2 * time.Hour // paused longer than this without a call going through: stop
	historyTransientWait = 5 * time.Minute
)

// historySource is how the import reaches the connectors (through the hub; a fake in tests).
type historySource interface {
	Archives(ctx context.Context) ([]history.ArchiveSource, error)
	Chats(ctx context.Context, id string) ([]history.HistoryChat, error)
	Page(ctx context.Context, id string, q history.HistoryQuery) (history.HistoryPage, error)
	Anchors(ctx context.Context, id string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error)
	Media(ctx context.Context, id, ref string) (history.Media, error)
}

// historyDriver is one import: its dependencies, and the state of the run it is in.
type historyDriver struct {
	prepare   func(context.Context, json.RawMessage, *[]int) error
	data      string
	src       historySource
	assets    func(context.Context) (Assets, error) // the knowledge base, open and writable
	cfg       func(context.Context) *history.KBHistory
	connected func() bool
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
	rng       *mrand.Rand
	logf      func(string, ...any)
	notify    func(ctx context.Context, source string, why historyReason)
	alerts    *historyAlerts
	calls     *sync.Mutex
	instance  string
	running   *atomic.Pointer[string]
	timeout   time.Duration

	// The run.
	// Only the source writer drains requests, including while it sleeps.
	inAnchorStep bool
	pollDeferred func(context.Context) (bool, error)

	lock        *historyLock
	key         []byte
	zone        *time.Location
	source      string
	sourceCfg   history.KBHistorySource
	info        history.ArchiveSource
	remotePacer *historyPacer // governs history_anchors, archive_media, and all non-local archive.history calls
	localPacer  *historyPacer // governs local sources and certified local pages
	// localPaceUsed tracks whether localPacer was restored or used, so non-local runs omit local_pace from status.json.
	localPaceUsed bool
	lastStepLocal bool
	pageOverride  int      // refreshed at the gate, separate from the anchor limit
	runLast       []string // kb.history run_last, refreshed at the gate: chats read only when no other is ready
	deferChats    []string // kb.history defer_chats, refreshed at the gate: chats held in history-only deferred state
	// localAnchorSeedDisabled disables fast local anchor seeding for the remainder of the current runSource execution
	// after a connector returns fill != "local" or refuses local paging (without persisting LocalSeed.Done).
	localAnchorSeedDisabled bool
	// dualTrack is true inside workLoop when local work (local anchor seed or archive.history) and remote anchor
	// search run side by side.
	dualTrack   bool
	pausedSince time.Time
	halted      error // a halt an image download met inside a page's write, acted on after it
	beatAt      time.Time
	// lastOK: the call before went through, with nothing but the interval since (no rest, pause or quiet period).
	lastOK bool
	// verifiedChats tracks kb chat IDs that received a usable page during the current runSource execution.
	// Preserving this across finishSearch avoids redundant visibility rechecks for chats already read in this run,
	// while a fresh run still rechecks restored checkpoints before emitting omission lines.
	verifiedChats map[string]bool
	// yields holds messages per page observed for each kb chat ID in the current runSource execution (observeYield),
	// and lastTurn the chat whose turn ended last: together they decide which ready chat reads next (nextHistoryWork).
	yields   map[string]float64
	lastTurn string
	// resumeTurn is the chat reference the previous run left in sourceStatus.Turn: it was stopped in the middle of
	// that chat's turn, so the chat is queued as interrupted.
	resumeTurn string
	// droppedMentions tracks mention-only anchor positions excluded by selection rules (bot sender / @all) during
	// the current runSource execution so subsequent syncPositions merges do not re-insert them.
	droppedMentions map[string]map[int64]bool
	// unreadableDuringSearch tracks chat IDs that answered unreadable while account-wide anchor search was still
	// in progress, holding them out of the active queue until finishSearch converges them with all searched years.
	unreadableDuringSearch map[string]bool
}

func (d *historyDriver) noteDroppedMentions(chatID string, positions []int64) {
	if len(positions) == 0 {
		return
	}
	if d.droppedMentions == nil {
		d.droppedMentions = map[string]map[int64]bool{}
	}
	m := d.droppedMentions[chatID]
	if m == nil {
		m = map[int64]bool{}
		d.droppedMentions[chatID] = m
	}
	for _, p := range positions {
		m[p] = true
	}
}

func (d *historyDriver) droppedMentionsFor(chatID string) map[int64]bool {
	if d.droppedMentions == nil {
		return nil
	}
	return d.droppedMentions[chatID]
}

// Halt ends a run: stop (write STOP, push; a person must look) or not (the import was turned off, the
// knowledge base closed, STOP was there already: the loop looks again later).
type Halt struct {
	stop bool
	why  historyReason
	// fromGate marks a refusal returned by gate (or an equivalent pre-call authorization check). A turn ended by
	// one keeps its resume note; other halts clear it before the run exits.
	fromGate bool
}

func (h *Halt) Error() string { return h.why.String() }

// halt is a Halt for the reason code, with its arguments as key, value pairs (historyReason).
func halt(stop bool, code string, kv ...string) *Halt {
	return &Halt{stop: stop, why: NewReason(code, kv...)}
}

// gateRefusal is a pre-call authorization/availability refusal outside gate itself, with the same resume semantics.
func gateRefusal(code string, kv ...string) *Halt {
	h := halt(false, code, kv...)
	h.fromGate = true
	return h
}

func HaltWhy(stop bool, why historyReason) *Halt { return &Halt{stop: stop, why: why} }

// failed is what a write or save of the import's own that failed with err ends the run with: a stop for code (with
// err's class), unless the run's context has ended, as it does when the manager shuts down. Then the failure is
// taken as the shutdown cutting it short, whatever err says: the run ends as the gate ends it then (ctx.Err()),
// nothing of the step is saved, and the next start does the step again (a page written twice adds nothing:
// the host writer). A failure that was real fails again then, and stops.
func failed(ctx context.Context, code string, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	return halt(true, code, "class", errClass(err))
}

// Host supplies the source, the owner's settings and the host-controlled archive.
// The driver never receives an engine or the selection document.
type Host interface {
	historySource
	Language(context.Context) Language
	Assets(context.Context) (Assets, error)
	HistorySettings(context.Context) *history.KBHistory
	History(context.Context) *history.KBHistory
	Location(context.Context) *time.Location
	Connected() bool
	Wake()
	Stopped(context.Context, string, Reason)
	Logf(string, ...any)
	EditHistory(context.Context, string, history.KBHistoryEdit) error
	RefreshNames(context.Context, string, []history.HistoryChat)
}

// Reason is why a run stopped, as the push says it.
type Reason = historyReason

// Driver shares one call lock and running source across a manager's tools and runs.
type Driver struct {
	host     Host
	instance string
	alerts   historyAlerts
	calls    sync.Mutex
	running  atomic.Pointer[string]
}

func NewDriver(h Host, instance string) *Driver { return &Driver{host: h, instance: instance} }

// Each invocation gets fresh pacing and scheduling state. Only persisted
// checkpoints and the lease cross process boundaries.
func (s *Driver) newRun(data string) *historyDriver {
	h := s.host
	return &historyDriver{
		data: data, src: h, assets: h.Assets, cfg: h.History, connected: h.Connected,
		now: time.Now, sleep: sleepCtx,
		rng:  mrand.New(mrand.NewPCG(mrand.Uint64(), mrand.Uint64())),
		logf: h.Logf, notify: h.Stopped, alerts: &s.alerts, calls: &s.calls, instance: s.instance, running: &s.running,
		timeout: CallTimeout,
	}
}

// RunOnce runs what is runnable now.
func (s *Driver) RunOnce(ctx context.Context, data string) error { return s.newRun(data).runOnce(ctx) }

// ReasonText is why for a person who reads language l.
func ReasonText(l Language, why Reason) string { return historyReasonText(l, why) }

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ReasonText is why the run halted, for a person who reads language l.
func (h *Halt) ReasonText(l Language) string { return historyReasonText(l, h.why) }
