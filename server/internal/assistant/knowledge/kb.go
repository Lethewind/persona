package knowledge

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The knowledge base is the assistant's (docs/assistant/knowledge.md "Who owns what"): the engine (internal/kb), its loop, its files
// under the data directory and its index rows in Postgres. Only the assistant writes them. The hub keeps the sources:
// what its connectors deliver is read over the bus (kb_sources.go), the posts their programs hand it come over the bus
// (kb_posts.go), and the hub's features that read the knowledge base ask here (kb_bus.go). The kb_* tools, the live
// context and the apps' /api/v1/kb routes (kb_routes.go) are local calls.
//
// How it is kept is the kb section of the manager's manager.json, laid over the hub's hello (ownconfig.go). The knowledge base opens (kbGet) once that came, the user's time zone could be read (the archive is
// put into it first, so nothing is written in another zone) and the data directory's lock is this process's; it
// closes while the assistant is not connected to the hub, so a process the hub no longer takes (its token replaced)
// lets the data directory go to the one it does.

const (
	kbPoll = 2 * time.Minute
	// kbChangedFloor is how soon after it was last read a connector that says it changed is read again (and the items):
	// a chatty connector cannot make every round read it.
	kbChangedFloor = time.Minute
	kbDebounce     = 5 * time.Second
	kbItemsPoll    = 30 * time.Minute
	// kbScanEvery is the least time between two runs of the steps that look at every chat or project: the archive
	// lane's compression, project rewrites and finished projects, and the topics lane (kbScans). Every message a
	// connector delivers kicks a round, five seconds on, and one such run reads and decodes every chat's and project's
	// meta.json (#21952: tens of thousands of files on a large archive, half the manager's CPU when it ran at every
	// kick); what they look for changes over minutes. A run that stopped at its cap with work left does not wait.
	kbScanEvery          = time.Minute
	kbCompressMax        = 8   // chats compressed per run
	kbRefreshProjectsMax = 3   // project rewrites per run
	kbTagItemsMax        = 3   // item tagging calls per run (40 items each); what is left goes on next round
	kbWaitingMost        = 200 // agents' turns kept until it opens
	// kbRetryWaiting is how soon the loop tries to open again while agents' turns wait for it (the user's zone not
	// read yet, the data directory still locked by the process before): not at the next round, two minutes on.
	kbRetryWaiting = time.Second
)

var (
	// ErrKBOff is the kbwire sentinel under the knowledge package's old name: the same object, so errors.Is keeps
	// working across the two names.
	ErrKBOff = kbwire.ErrKBOff
	// ErrKBNotOpen: it is on but not open yet (no word from the hub yet, the user's time zone not readable, the data
	// directory another process's).
	ErrKBNotOpen = errors.New("the knowledge base is not open yet; try again in a moment")
)

// kbState is the knowledge base's part of the Service.
type kbState struct {
	owner       kbOwnerState // encrypted owner identities and their source provenance (kb_owner.go)
	events      kbEventQueue // bounded, asynchronous notifications (kb_events.go)
	dir, keyDir string       // "" dir: none (unit tests that do not need one)
	kick        chan struct{}
	wake        chan struct{}          // the loop looks again at once (kbWake)
	cur         atomic.Pointer[Opened] // nil while not open

	open    sync.Mutex // opening and closing
	store   *kb.Store
	key     []byte
	unlock  func()
	passed  bool // the one-time passes ran (once a process)
	ended   bool // the service ended (kbEnd): never opened again
	notOpen time.Time

	// sourceWrites lets deletion finish after already running connector reads and writes.
	sourceWrites     sync.Mutex
	postWrites       sync.Mutex // separate: a connector read may synchronously submit posts
	itemWrites       sync.Mutex // serializes the unified item ingestion core (pull CollectItems and push PutItems) and Forget's item deletion; lock order is sourceWrites → postWrites → itemWrites
	archiveCleanupMu sync.Mutex
	archiveCleanup   map[string]archiveReservation
	mu               sync.Mutex
	archivedAt       map[string]time.Time        // connector id → when its archive was last asked (kb_sources.go)
	changed          map[string]bool             // connectors that said their chats changed: read at the next round (kbChangedFloor)
	itemsNew         bool                        // a connector said its items changed: collected at the next round
	agentAt          map[string]time.Time        // agent → when its turn last went into a project timeline (kb_bus.go)
	waiting          []assistantwire.KBAgentTurn // turns that came before it opened
	postsDirty       atomic.Bool                 // posts came in since the post archive's index was written (kb_posts.go)
	retries          kb.Retries                  // the steps' backoffs, kept across the engines built one after another

	history    kbHistoryShared   // the history import's loop (kbhistory_service.go; the import is the knowledge-history module's)
	selection  kbSelectionState  // what is brought in and kept (kb_selection.go)
	organizing kbOrganizingState // the organizing switch and its limits (kb_organizing_settings.go)
	pacing     kbPacingState     // the rewrite pacing (kb_pacing.go)
}

// Opened is the open knowledge base and the hub's settings it was opened with.
type Opened struct {
	eng *kb.Engine
	set assistantwire.KBSettings
}

// kbIndex is the optional Postgres index of the entities (internal/db implements it).
type kbIndex interface {
	PutKBEntity(ctx context.Context, kind, id, name, importance string, relevance int, tags []string, oneLine string, updated time.Time) error
	DeleteKBEntities(ctx context.Context, kind string, ids []string) error
}

// Settings is manager.json's kb section, laid over the hub's hello (ownconfig.go); nil before the first hello.
func (c *Component) Settings(ctx context.Context) *assistantwire.KBSettings {
	if c.kb.dir == "" {
		return &assistantwire.KBSettings{Off: true}
	}
	return c.host.Hello(ctx).KB
}

// On: the hub keeps a knowledge base (open or not yet).
func (c *Component) On(ctx context.Context) bool {
	set := c.Settings(ctx)
	return set != nil && !set.Off
}

// Get is the knowledge base, opened with the hub's settings now: errKBOff when the hub has none, errKBNotOpen while
// it cannot open yet.
func (c *Component) Get(ctx context.Context) (*kb.Engine, error) {
	set := c.Settings(ctx)
	switch {
	case set == nil:
		return nil, ErrKBNotOpen
	case set.Off:
		return nil, ErrKBOff
	}
	if o := c.kb.cur.Load(); o != nil && sameKBSettings(o.set, *set) {
		return o.eng, nil
	}
	return c.kbOpen(ctx, *set)
}

func sameKBSettings(a, b assistantwire.KBSettings) bool {
	return a.ReadOnly == b.ReadOnly && a.Off == b.Off && a.TextDays == b.TextDays && a.AttachmentDays == b.AttachmentDays &&
		a.TrashDays == b.TrashDays && a.SelectDays == b.SelectDays && a.ProjectsExistingOnly == b.ProjectsExistingOnly && a.AliasExpand == b.AliasExpand && slices.Equal(a.ExtraDirs, b.ExtraDirs) &&
		maps.Equal(a.AttachmentDaysBySource, b.AttachmentDaysBySource)
}

// kbOpen opens the knowledge base with set: the data directory's lock, the store put into the user's zone, the
// one-time passes, an engine with set's limits (a new one when the hub's settings changed).
func (c *Component) kbOpen(ctx context.Context, set assistantwire.KBSettings) (*kb.Engine, error) {
	k := &c.kb
	k.open.Lock()
	if k.ended {
		k.open.Unlock()
		return nil, ErrKBNotOpen
	}
	if o := k.cur.Load(); o != nil && sameKBSettings(o.set, set) {
		k.open.Unlock()
		return o.eng, nil
	}
	e, err := c.kbOpenLocked(ctx, set)
	if err != nil {
		logNotOpen := time.Since(k.notOpen) > time.Minute
		if logNotOpen { // said once a minute
			k.notOpen = time.Now()
		}
		k.open.Unlock()
		if logNotOpen {
			c.host.Logf("kb: not open: %v", err)
		}
		return nil, ErrKBNotOpen
	}
	k.open.Unlock()
	c.TakeWaiting(e)
	c.host.AttendResume(e) // the meetings attended before it opened (a restart) go on from their live logs (meeting_feed.go)
	return e, nil
}

func (c *Component) kbOpenLocked(ctx context.Context, set assistantwire.KBSettings) (*kb.Engine, error) {
	k := &c.kb
	if set.ReadOnly {
		st, err := kb.OpenReadOnly(k.dir)
		if err != nil {
			return nil, err
		}
		e := &kb.Engine{Store: st, Logf: c.host.Logf, TextDays: set.TextDays, AttachmentDays: set.AttachmentDays, TrashDays: set.TrashDays, SelectDays: set.SelectDays, AttachmentDaysBySource: set.AttachmentDaysBySource, RecordingDaysFunc: c.host.RecordingTextDaysNow, AudioDaysFunc: c.host.RecordingAudioDaysNow, MinutesDaysFunc: c.host.MinutesDaysNow, ExtraDirs: kbReadDirs(set.ExtraDirs), LexiconDir: c.kb.dir, AliasExpand: set.AliasExpand,
			Selection: c.kbSelectionNow, TopicsOn: c.host.TopicsNow}
		k.cur.Store(&Opened{eng: e, set: set})
		return e, nil
	}
	loc, ok := c.kbZone(ctx)
	if !ok {
		return nil, errors.New("the user's time zone could not be read")
	}
	if k.store == nil {
		if err := os.MkdirAll(k.dir, 0o700); err != nil {
			return nil, err
		}
		unlock, err := lockKBDir(k.dir)
		if err != nil {
			return nil, err
		}
		st, err := kb.NewStore(k.dir)
		if err != nil {
			unlock()
			return nil, err
		}
		if k.keyDir != "" && k.key == nil {
			if key, err := kb.LoadOrCreateHandleKey(k.keyDir); err != nil {
				c.host.Logf("kb: identity hints off: %v", err) // never the key
			} else {
				k.key = key
			}
		}
		k.store, k.unlock = st, unlock
		if err := c.kbOwnerOpen(k.key); err != nil {
			c.host.Logf("kb: owner identities unavailable")
		}
	}
	c.kbRezone(k.store, loc)
	// The models are counted per lane run (kb_lanes.go: kbCounted, through the run's context).
	// Retries: the steps' backoffs carry over to the engine after this one (the hub's settings changed; #4247).
	e := &kb.Engine{Store: k.store, Retries: &k.retries, Model: kbCounted("kb", c.kbModel("kb")), ModelFor: func(id string) kb.Model { return kbCounted(id, c.kbModel(id)) },
		Owner: c.host.Owner(ctx), Logf: c.host.Logf, TextDays: set.TextDays, AttachmentDays: set.AttachmentDays, TrashDays: set.TrashDays, SelectDays: set.SelectDays, AttachmentDaysBySource: set.AttachmentDaysBySource, HandleKey: k.key, Index: c.kbIndexEntity, Unindex: c.kbUnindex, RecordingDaysFunc: c.host.RecordingTextDaysNow, AudioDaysFunc: c.host.RecordingAudioDaysNow, MinutesDaysFunc: c.host.MinutesDaysNow, TranscriptionReady: c.host.TranscriptionReadyCached, EarlierMeetingsInAnswers: true, Changed: c.kbChanged, MineObserved: c.kbObserveOwner,
		Selection: c.kbSelectionNow, TopicsOn: c.host.TopicsNow, AliasExpand: set.AliasExpand, LexiconDir: c.kb.dir,
		ProjectsExistingOnly: func() bool { return set.ProjectsExistingOnly },
		Pacing:               c.kbPacingNow, // how often the steps may rewrite (kb_pacing.go)
		// All-day recordings: the recap time from the evening routine's; their names and the day's
		// push are the recording module's (recordingHook below).
		DayRecapClock: c.host.EveningClock,
		// A recording that says no language has its minutes, summary and recap in the owner's.
		OwnerLanguage: c.host.OwnerLanguage}
	// The recording module's: the minutes' push, the live log's and meeting.json's changes, the day recordings' names
	// and the day's push (none without it).
	c.host.RecordingHook(e)
	// The Lark user sync's messages the Lark gateway already archived are received but not written again
	// (kb/align_gateway.go); every other source's pass through untouched.
	e.Align = kb.NewGatewayAligner(e.Store)
	e.ObserveChanges()
	e.ExtraDirs = kbReadDirs(set.ExtraDirs)
	if !k.passed {
		k.passed = true
		// Projects from before keywords existed get them at their next rewrite: the active ones are rewritten now (a
		// few a run), so their Moments (company feed) posts can be found. Once: a marker in the data directory says it
		// ran, and later starts mark nothing (kb/moments_link.go).
		if n := e.SeedKeywords(60 * 24 * time.Hour); n > 0 {
			c.host.Logf("kb: %d project(s) to be rewritten for their keywords", n)
		}
		if n := e.IgnoreNoiseProjects(); n > 0 {
			c.host.Logf("kb: %d project(s) from notifications marked ignored", n)
		}
		if n := e.PruneProjectAliases(); n > 0 {
			c.host.Logf("kb: took %d alias(es) off projects: other projects' names, too generic, or past the bound", n)
		}
		if n := e.RetagMail(); n > 0 {
			c.host.Logf("kb: %d mail chat(s) queued to be tagged again under the current rules", n)
		}
		if changed, err := e.WriteIndex(); err != nil {
			c.host.Logf("kb: refresh INDEX.md: %v", err)
		} else if changed {
			c.host.Logf("kb: refreshed INDEX.md")
		}
		if orphans := e.Store.OrphanChatDirs(); len(orphans) > 0 {
			c.host.Logf("kb: found %d orphan chat dir(s) without meta.json", len(orphans))
		}
		if n := e.DedupeLarkSyncChats(); n > 0 {
			c.host.Logf("kb: removed %d duplicate larksync message(s) already archived by the gateway", n)
		}
		if n := e.ClearStaleCompressBackoff(); n > 0 {
			c.host.Logf("kb: cleared stale compression backoff on %d chat(s) for re-run", n)
		}
	}
	k.cur.Store(&Opened{eng: e, set: set})
	return e, nil
}

// Close lets the knowledge base go (the data directory's lock with it) while the assistant is not connected. It
// opens again when it is next needed.
func (c *Component) Close() {
	k := &c.kb
	k.open.Lock()
	defer k.open.Unlock()
	c.closeLocked()
}

// End lets the knowledge base go for good: the service stops (BusHub.Serve ends). A call after it finds the knowledge
// base not open instead of opening it again: a debounced timer that fires late (the directions, the direction tree, a
// meeting's live event, an attending look) would otherwise take the data directory's lock back while the process
// winds down, from the manager taking over, and write into the directory after the hand-over (#5510). The kernel runs
// it as the module's stop hook (module.go); outside this package only tests call it, a test hook as Request is
// (kb_bus.go).
func (c *Component) End() {
	c.host.RecordingWait(5 * time.Second) // the recording module's sockets, runs and answers first (they write into it)
	k := &c.kb
	k.open.Lock()
	defer k.open.Unlock()
	k.ended = true
	c.closeLocked()
}

// closeLocked closes the open knowledge base; c.kb.open is held.
func (c *Component) closeLocked() {
	k := &c.kb
	k.cur.Store(nil)
	if k.store != nil {
		if err := k.store.CloseArchive(); err != nil {
			c.host.Logf("kb: %v", err)
		}
	}
	if k.unlock != nil {
		k.unlock()
	}
	k.store, k.unlock = nil, nil
}

// kbError is what the hub gets for a call the knowledge base cannot take now: kb_unavailable while it is not open
// (the hub answers 503, try again).
func kbError(err error) error {
	if errors.Is(err, kb.ErrReadOnly) {
		return &rpc.Error{Code: assistantwire.CodeKBReadOnly, Message: err.Error()}
	}
	if errors.Is(err, ErrKBOff) {
		return &rpc.Error{Code: assistantwire.CodeKBDisabled, Message: err.Error()}
	}
	if errors.Is(err, ErrKBNotOpen) {
		return &rpc.Error{Code: assistantwire.CodeKBUnavailable, Message: err.Error()}
	}
	return err
}

// kbIndexEntity mirrors an entity into the index table, when the store has one.
func (c *Component) kbIndexEntity(kind, id, name string, t kb.Tagging, one string, updated time.Time) {
	idx, ok := c.host.Store().(kbIndex)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := idx.PutKBEntity(ctx, kind, id, name, t.Importance, t.Relevance, t.Tags, one, updated); err != nil {
		c.host.Logf("kb index: %v", err)
	}
}

// kbUnindex removes index rows (recordings deleted or past their retention), when the store has an index.
func (c *Component) kbUnindex(kind string, ids []string) {
	idx, ok := c.host.Store().(kbIndex)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := idx.DeleteKBEntities(ctx, kind, ids); err != nil {
		c.host.Logf("kb index: %v", err)
	}
}

// kbZone is the user's time zone the archive is written in (as location reads it); false while the assistant's
// settings cannot be read: then the archive is not moved (into the machine's zone, and back a round later) and nothing
// is written.
func (c *Component) kbZone(ctx context.Context) (*time.Location, bool) {
	return c.host.SavedZone(ctx)
}

// kbRezone keeps the archive in the user's time zone (kb/zone.go): the days and times written in another (the hub's
// own, UTC, or before the user moved) are moved into it.
func (c *Component) kbRezone(st *kb.Store, loc *time.Location) {
	n, err := st.Rezone(loc)
	if n > 0 {
		c.host.Logf("kb: %d chat(s) / timeline(s) moved into %s", n, loc)
	}
	if err != nil {
		c.host.Logf("kb: %v", err)
	}
}

// fileWaiting files the agents' turns that wait for the knowledge base, when it can open now (the hub's settings
// just came, kept from the hello).
func (c *Component) fileWaiting(ctx context.Context) {
	if !c.Waiting() {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if e, err := c.Get(cctx); err == nil {
		c.TakeWaiting(e)
	} else {
		c.Wake() // the loop tries again (the user's zone not read yet, the data directory still locked)
	}
}

// Waiting: agents' turns wait for the knowledge base to open.
func (c *Component) Waiting() bool {
	c.kb.mu.Lock()
	defer c.kb.mu.Unlock()
	return len(c.kb.waiting) > 0
}

// Wake has the loop look again now, without kbKick's wait for more news.
func (c *Component) Wake() {
	select {
	case c.kb.wake <- struct{}{}:
	default:
	}
}

// kbNoteKick notes what a kb.kick says changed: that connector's chats are read at the next round (kbConnectors), or
// the items collected, even before their poll interval; at most every kbChangedFloor.
func (c *Component) kbNoteKick(k assistantwire.KBKick) {
	c.kb.mu.Lock()
	defer c.kb.mu.Unlock()
	switch {
	case k.Scope == string(connector.ScopeItems):
		c.kb.itemsNew = true
	case k.Connector != "":
		if c.kb.changed == nil {
			c.kb.changed = map[string]bool{}
		}
		c.kb.changed[k.Connector] = true
	}
}

// kbItemsDue says whether a round collects the items, last collected at last: every kbItemsPoll, or the round after a
// connector said its items changed (at most every kbChangedFloor).
func (c *Component) kbItemsDue(last time.Time) bool {
	c.kb.mu.Lock()
	defer c.kb.mu.Unlock()
	since := time.Since(last)
	due := since >= kbItemsPoll || c.kb.itemsNew && since >= kbChangedFloor
	if due {
		c.kb.itemsNew = false
	}
	return due
}

// kbKick has the loop go round soon (a source has something new).
func (c *Component) kbKick() {
	select {
	case c.kb.kick <- struct{}{}:
	default:
	}
}

// Connected: the assistant is connected to the hub now (true for a hub that cannot tell, the unit tests' fake).
func (c *Component) Connected() bool { return c.host.Connected() }

// loop archives, compresses and keeps up the knowledge base, every two minutes (five seconds after a kick, which
// also has the connector that changed read then), from when the assistant first connected until ctx ends. Each round
// starts the lanes (kb_lanes.go) that are not still running. While it is not connected the knowledge base is closed,
// once no lane runs (a lane started goes on to the end of its run with the engine it started with, as a round did). A
// mesh member's waits: the center's knowledge base is the group's (docs/server/mesh.md), this one's stays as it was.
func (c *Component) loop(ctx context.Context) {
	if c.kb.dir == "" {
		return
	}
	ctx = ai.Background(ctx)   // its model calls give their turn back when queued under a connection's cap (ai/limit.go)
	go c.host.FinalPasses(ctx) // hub transcription's final passes (meeting_transcribe_final.go)
	var r Rounds
	lanes := c.LaneSet(&r)
	var debounce <-chan time.Time // a kick's round, kbDebounce after it
	t := time.NewTicker(kbPoll)
	defer t.Stop()
	for {
		switch {
		case !c.Connected():
			if !lanes.busy() {
				c.Close()
			}
		case !c.host.Hello(ctx).Assistant.Standby:
			if e, err := c.Get(ctx); err == nil {
				c.TakeWaiting(e) // turns that came while it could not open, also when another call opened it
				lanes.startDue(func() bool { return c.kbPrepare(ctx, e) }, func(l *Lane) { c.RunLane(ctx, e, l) })
			}
		}
		var soon <-chan time.Time
		if c.Waiting() {
			soon = time.After(kbRetryWaiting)
		}
		select {
		case <-ctx.Done():
			return
		case <-soon:
		case l := <-lanes.done:
			lanes.ended(l) // a lane that became due while it ran starts now
		case <-c.kb.wake:
			lanes.tick()
		case <-t.C:
			lanes.tick()
		case <-c.kb.kick:
			if debounce == nil { // a round in kbDebounce, for what else comes meanwhile; the loop goes on handling the rest
				debounce = time.After(kbDebounce)
			}
		case <-debounce:
			debounce = nil
			lanes.tick()
		}
	}
}

// Rounds is when the archive lane last did what it does less often than every run (only that lane touches it).
type Rounds struct {
	items, prune, links time.Time
	lark                time.Time // the Lark minutes and documents import (kb_lark.go)
	tagMore             bool      // item tagging stopped at its cap with untagged items left
	scan                kbScans   // compression, project rewrites and finished projects (kbScanEvery)
}

// kbScans is when a lane's steps that look at every chat or project last ran, and whether they stopped at a cap with
// work left: they run again at the first round kbScanEvery after the last run, or at the next round when work was
// left (an import's catch-up is not slowed down). The zero value runs at once.
type kbScans struct {
	last time.Time
	more bool
	// state is what other lanes read of it (the organize lane asks whether the topics lane has work left, kb_organize.go),
	// so it alone is atomic: 0 no run yet, 1 the last run left no work, 2 it stopped at its cap with work left.
	state atomic.Int32
}

// due reports whether the steps run in a round at now.
func (r *kbScans) due(now time.Time) bool {
	return r.last.IsZero() || r.more || now.Sub(r.last) >= kbScanEvery
}

// ran records a run that started at now, and whether it stopped at a cap with work left.
func (r *kbScans) ran(now time.Time, more bool) {
	r.last, r.more = now, more
	r.state.Store(map[bool]int32{false: 1, true: 2}[more])
}

// settled reports whether the lane has run, and its last run left no work: another lane may call it.
func (r *kbScans) settled() bool { return r.state.Load() == 1 }

// kbPrepare is what a round checks before it starts lanes, quickly, on the loop's goroutine: nothing when the
// knowledge base is read-only or the user's zone cannot be read (false: the lanes wait for the next round); else the
// owner's name for the models' prompts read again. Moving the archive into the user's zone (Store.Rezone, which waits
// for the archive's lock) is the archive lane's first step, so the loop never waits behind a lane's writes.
func (c *Component) kbPrepare(ctx context.Context, e *kb.Engine) bool {
	if e.Store.ReadOnly() || !c.Writable(ctx) {
		return false
	}
	if _, ok := c.kbZone(ctx); !ok {
		c.host.Logf("kb: the user's time zone could not be read: archiving waits for the next round")
		return false
	}
	e.SetOwner(c.host.Owner(ctx)) // the lanes read it while they run
	return true
}

// kbArchiveLane is one run of the archive lane (kb_lanes.go): its steps one after another, each under kbRun so a panic
// in one is logged and the steps after it still run. First the archive is kept in the user's zone (kb/zone.go), before
// anything is archived in it.
func (s *Component) kbArchiveLane(ctx context.Context, e *kb.Engine, r *Rounds) {
	loc, ok := s.kbZone(ctx)
	if !ok {
		return // read a moment ago (kbPrepare); the next round tries again
	}
	s.guarded(ctx, func() { s.kbRezone(e.Store, loc) })
	s.guarded(ctx, func() { s.Connectors(ctx, e) }) // mail, GitHub, the plugins'…, each when it is due
	// The steps that look at every chat or project: at most every kbScanEvery, sooner while one stopped at its cap.
	if now := time.Now(); r.scan.due(now) {
		more := false
		s.guarded(ctx, func() {
			for i, c := range e.DueForCompression(time.Now()) {
				if i >= kbCompressMax {
					more = e.Model != nil // without a model Compress does nothing, and the same chats stay due
					break
				}
				if ctx.Err() != nil {
					break
				}
				if err := e.Compress(ctx, c); err != nil {
					if ai.IsPaused(err) || ai.IsNotConfigured(err) { // the chats stay due: compressed once the connection or a model is back (the lane says it has none)
						break
					}
					s.host.Logf("kb: compress %s: %v", c.ID, err)
				}
			}
		})
		s.guarded(ctx, func() {
			if e.RefreshProjects(ctx, kbRefreshProjectsMax) >= kbRefreshProjectsMax {
				more = true
			}
		})
		// Projects whose chats have all ended at their source (pull requests merged or closed) and stayed quiet are
		// finished, without a model (#9427, kb/chat_state.go); one with an unfinished to-do filed under it stays.
		s.guarded(ctx, func() {
			if done := e.FinishProjects(time.Now(), s.ProjectBusy(ctx, e)); len(done) > 0 {
				s.host.Logf("kb: finished %d project(s) whose chats have all ended: %s", len(done), strings.Join(done, ", "))
			}
		})
		r.scan.ran(now, more)
	}
	// Recordings: those past recording_days go, or keep only their minutes until minutes_days (every run: a setting may
	// just have shortened), complete ones get their summary (their minutes are the minutes lane's). The retention is
	// the knowledge base's own and runs without the recording module too (kb.RetentionWithoutRecordingModule); the
	// sweeps and the summaries are the module's and do nothing without it.
	s.guarded(ctx, func() {
		if n := e.PruneRecordings(time.Now()); n > 0 {
			s.host.Logf("kb: pruned %d recording(s)", n)
		}
		s.host.MeetingRoomsSweep(ctx, e) // the rooms of transcripts cut, and of recordings gone (meeting_room.go)
		s.host.HubSweep(e)               // the audio sockets and jobs of transcripts cut (meeting_transcribe.go)
		e.RecordingProvider().SummarizeRecordings(ctx, 3)
	})
	// Same work under two names, and the Moments (company feed) posts about each project: a few model calls every half hour.
	if time.Since(r.links) >= kbItemsPoll {
		r.links = time.Now()
		s.guarded(ctx, func() {
			if n := e.DedupeProjects(ctx, 4); n > 0 {
				s.host.Logf("kb: merged %d duplicate project(s)", n)
			}
			if n := e.LinkMoments(ctx, 3); n > 0 {
				s.host.Logf("kb: linked %d 公司圈 post(s) to projects", n)
			}
		})
	}
	switch {
	case s.kbItemsDue(r.items):
		r.items = time.Now()
		s.guarded(ctx, func() { r.tagMore = s.CollectItems(ctx, e, r.tagMore) })
	case r.tagMore: // untagged items left past the last run's cap
		s.guarded(ctx, func() { r.tagMore = s.kbTagItems(ctx, e, r.tagMore) })
	}
	// The owner's Lark minutes and document titles, through lark-cli (kb.lark_minutes, off by default).
	s.guarded(ctx, func() { s.LarkMinutes(ctx, e, r) })
	daily := time.Since(r.prune) >= 24*time.Hour
	if daily {
		r.prune = time.Now()
		s.guarded(ctx, func() {
			if n := e.Prune(time.Now()); n > 0 {
				s.host.Logf("kb: pruned %d day(s) and document(s)", n)
			}
		})
	}
	s.guarded(ctx, func() { s.PostsUpkeep(e, daily) })
}

// guarded calls f, turning a panic into a log line with its stack: one malformed message must not stop the loop,
// but the part it broke must still leave a trace to debug.
func (c *Component) guarded(ctx context.Context, f func()) {
	defer func() {
		if r := recover(); r != nil {
			c.host.Logf("kb: panic: %v\n%s", r, debug.Stack())
		}
	}()
	if ctx.Err() == nil {
		f()
	}
}

// kbTextRetention is how long the knowledge base keeps text (kb.text_days, a year by default).
func kbTextRetention(e *kb.Engine) time.Duration {
	days := e.TextDays
	if days <= 0 {
		days = 365
	}
	return time.Duration(days) * 24 * time.Hour
}

// ExpandHome turns a leading "~/" into this machine's home.
func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// ExtraDirs are manager.json's kb.extra_dirs as written, for CLAUDE.md (none while the knowledge base is off).
func (c *Component) ExtraDirs(ctx context.Context) []string {
	if set := c.Settings(ctx); set != nil && !set.Off {
		return set.ExtraDirs
	}
	return nil
}

// ProjectBusy is FinishProjects' busy: whether an unfinished to-do is filed under a project. A to-do keeps the slug it
// was filed under when that project is merged into another, so each is resolved as ownProject does (FindProject follows
// MergedInto) and the live project it lands on is busy; the slug as written stays busy too, and when it resolves to
// nothing live every project it was merged into along the way is busy, so none is finished on a guess. While the to-dos
// can't be read every project counts as busy.
func (c *Component) ProjectBusy(ctx context.Context, e *kb.Engine) func(slug string) bool {
	filed, err := c.host.OpenTodoProjects(ctx)
	if err != nil {
		return func(string) bool { return true }
	}
	open := map[string]bool{}
	var projects *kb.ProjectLookup
	if e != nil && len(filed) > 0 {
		projects = e.ProjectLookup() // once per round, not once per to-do (#15539)
	}
	for _, slug := range filed {
		open[slug] = true
		if projects == nil {
			continue
		}
		if p := projects.Find(slug); p != nil {
			open[p.Slug] = true
			continue
		}
		for p, ok := projects.Project(slug); ok && p.MergedInto != "" && !open[p.MergedInto]; p, ok = projects.Project(p.MergedInto) {
			open[p.MergedInto] = true
		}
	}
	return func(slug string) bool { return open[slug] }
}

// Dir is the data directory the knowledge base is kept in; "" when there is none.
func (c *Component) Dir() string { return c.kb.dir }

// Current is the open knowledge base's engine, without opening it; nil while it is not open.
func (c *Component) Current() *kb.Engine {
	if o := c.kb.cur.Load(); o != nil {
		return o.eng
	}
	return nil
}
