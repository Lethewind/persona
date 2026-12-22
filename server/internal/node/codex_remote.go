package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
)

var errCodexNoOwner = errors.New("没有可共享的 app-server 运行入口")

// An active-writer answer means this app-server did not accept the thread. Nothing was delivered, and trying another
// server would only contend for the same writer lock; continue through the original owner or wait for it to disconnect.
func codexWriterConflict(err error) error {
	var re *codexError
	if !errors.As(err, &re) || !codexdaemon.WriterConflict(re.Code, re.Message) {
		return nil
	}
	return refusal(assistantwire.CodeCodexWriterBusy, codexdaemon.WriterBusyMessage,
		map[string]any{"detail": re.Error()})
}

type remotePlan struct {
	item, turn, text string
	cancel           context.CancelFunc
}

func (p *remotePlan) stop() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

type codexPlanDecisionKey struct{}

type codexPlanDecision struct {
	owner     *codexRemote
	plan      *remotePlan
	afterMode string
}

type remoteThread struct {
	id, publicID, title, cwd, path, status, turn, parent, partial string
	// ended is the last turn turn/completed ended: a snapshot read before it (join, activeTurn, the metadata read)
	// does not bring it back, and its completion arriving again is not another end (#5598).
	ended string
	// model and effort are what the app-server says the thread is configured with (codex_effort.go); "" unknown / unset.
	model, effort       string
	serviceTier         string
	serviceTierRevision uint64
	// failure / failureKind: the latest turn failed, as turn/completed said it (status failed, its error, #2185);
	// cleared when a turn starts. Session.TurnError / TurnErrorKind, before the rollout has it.
	failure, failureKind string
	interrupted          bool
	// personaTurn / startingPersonaTurn / externalTurn distinguish turns Persona started (turn/start) from turns
	// started outside Persona (e.g. a desktop app or direct terminal client on the same app-server, #12604).
	personaTurn         string
	startingPersonaTurn bool
	externalTurn        bool
	joined              bool
	archived            bool // app-server notified thread/archived; cleared on thread/unarchived or new turn
	// provisional marks an in-flight coldResume pre-registration: incoming requests and notifications for the thread
	// are accepted, while codexOwner does not advertise ownership until thread/resume succeeds.
	provisional bool
	// ready is closed when an in-flight provisional coldResume finishes (success or rollback), so early approval
	// responses wait for ownership confirmation before forwarding their reply.
	ready chan struct{}
	// pinnedSeq is the refreshSeq when coldResume registered or completed this thread; refreshes started with an
	// older snapshot sequence must preserve it instead of dropping it as unloaded.
	pinnedSeq uint64
	buffer    *strings.Builder
	lastDelta time.Time
	created   time.Time // local thread/start completed while a loaded-list snapshot was in flight
	revision  uint64
	files     map[string][]string
	plan      *remotePlan
	checklist codexChecklist
}

type remoteAsk struct {
	cancel              context.CancelFunc
	thread, interaction string
}

type codexRemote struct {
	n          *Node
	spec       proto.CodexServer
	generation string
	wire       *codexConn
	socket     *websocket.Conn
	// cdxWrap is the stable engine Remote adapter for this connection; the
	// engine compares owners by interface identity across two reads.
	cdxWrapOnce           sync.Once
	cdxWrap               *cdxRemote
	ctx                   context.Context
	cancel                context.CancelFunc
	done                  chan struct{}
	once                  sync.Once
	delivery              sync.Mutex
	mu                    sync.Mutex
	threads               map[string]remoteThread
	asks                  map[string]*remoteAsk
	joins                 sessionexec.Queue
	finished              map[string]bool
	ready                 bool
	userAgent, platformOs json.RawMessage
	// models: the efforts each model takes, from model/list (codex_effort.go); nil until read.
	models map[string]codexModelEfforts
	// slow: loaded threads whose last thread/read timed out; read again only after codexRetryWait (codex_backoff.go).
	slow map[string]codexSlowRetry
	// seen: what the refreshes learned about each loaded thread, listed or not; an id is forgotten once it is no
	// longer loaded, so this follows the loaded list.
	seen map[string]codexSeen
	// readWait, refreshWait: one thread/read's timeout and a whole refresh's; 0 is codexReadWait, codexRefreshWait.
	readWait, refreshWait time.Duration
	// refreshSeq orders refresh snapshots against coldResume updates so a refresh started before thread/resume
	// never drops a newly cold-activated thread.
	refreshSeq uint64
	// A loaded-list snapshot can outlive the startup that created its thread.
	// Keep discarded starts out of the registry until the server drops them.
	discardedStarts map[string]time.Time
	// Shared paginated thread/loaded/list cache and singleflight for background joins (#13578).
	loadedAt     time.Time
	loadedSet    map[string]bool
	loadedActive *codexLoadedFlight
	// Bounded background join dispatcher for this app-server instance (#13578).
	// The queue book lives in codexdaemon; joinMu serialises its access.
	joinMu    sync.Mutex
	joinBook  *codexdaemon.JoinQueue
	refreshWG sync.WaitGroup
}

type codexLoadedFlight struct {
	done chan struct{}
	set  map[string]bool
	err  error
}

// codexLoadedCacheTTL bounds how long background joins share one paginated thread/loaded/list snapshot.
var codexLoadedCacheTTL = 2 * time.Second

// codexSeen is what refreshes keep about a loaded thread besides its listing (#12517).
type codexSeen struct {
	// ephemeral: its read said ephemeral, one of the app-server's own background jobs (a title, a sub-Agent helper).
	// A thread is ephemeral or not from its creation, so it is not read again while it stays loaded.
	ephemeral bool
	// read: when a refresh last had its thread/read end on its own, answered, failed or timed out (readOrder).
	read time.Time
	// cut: when a refresh last sent its thread/read and ran out of its own time before the read ended. That is not a
	// read: counted as one, the same threads would be cut on every refresh that falls short the same way (readOrder).
	cut time.Time
}

// A refresh reads the loaded threads a few at a time, each read with its own timeout inside the refresh's: one slow
// thread neither uses up the others' time nor fails them with it.
const (
	codexRefreshWait = 20 * time.Second
	codexReadWait    = 5 * time.Second
	codexReadWorkers = 4
)

func (n *Node) ensureCodexRemote(ctx context.Context, spec proto.CodexServer) {
	r := n.codices
	r.mu.Lock()
	old := r.remotes[spec.ID]
	if old != nil && old.spec == spec {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	now, print := time.Now(), codexEndpointPrint(spec.Endpoint) // a few lstats, outside the lock
	r.mu.Lock()
	old = r.remotes[spec.ID]
	if old != nil && old.spec == spec || old == nil && !r.retryDue(spec, now, print) { // codex_backoff.go
		r.mu.Unlock()
		return
	}
	r.attempted(spec, now, print)
	cctx, cancel := context.WithCancel(ctx)
	c := &codexRemote{n: n, spec: spec, generation: newUUID(), ctx: cctx, cancel: cancel, done: make(chan struct{}), threads: map[string]remoteThread{}, asks: map[string]*remoteAsk{}, finished: map[string]bool{}}
	r.remotes[spec.ID] = c
	r.mu.Unlock()
	if old != nil {
		old.close()
	}
	go c.run()
}

// The endpoint validation, socket-alias and dial cores live in
// agentexec/codex/codexdaemon (W9-A5a); the node keeps these same-name shells
// so call sites and white-box tests are unchanged.
func validateCodexEndpoint(endpoint string) (string, *http.Client, error) {
	return codexdaemon.ValidateEndpoint(endpoint, privateSocket)
}

func codexSocketPath(path string) (string, error) { return codexdaemon.SocketPath(path) }

func (c *codexRemote) run() {
	reached := false // the handshake went through: the endpoint's backoff ends (codex_backoff.go)
	defer func() {
		c.close()
		c.n.codices.mu.Lock()
		if c.n.codices.remotes[c.spec.ID] == c {
			delete(c.n.codices.remotes, c.spec.ID)
			c.n.codices.attemptEnded(c.spec, reached)
		}
		c.n.codices.mu.Unlock()
	}()
	target, client, err := validateCodexEndpoint(c.spec.Endpoint)
	if err != nil {
		diag := codexDiagEndpointInvalid
		if c.spec.Endpoint == codexhome.ControlEndpoint(c.spec.Home) && codexDaemonSocketGone(c.spec.Home) != nil {
			diag = codexDiagSocketGone
		}
		c.n.codices.setRemoteDiag(c.spec.Endpoint, diag)
		return
	}
	socket, status, returned, err := dialCodex(c.ctx, target, client)
	if err != nil {
		if status != 0 {
			c.n.codices.mu.Lock()
			lines := c.n.codices.noteRejected(c.spec.Endpoint, status, returned)
			c.n.codices.mu.Unlock()
			for _, l := range lines {
				fmt.Fprintf(os.Stderr, "node: %s\n", l)
			}
		}
		diag := codexDiagUnreachable
		if c.spec.Endpoint == codexhome.ControlEndpoint(c.spec.Home) && codexDaemonSocketGone(c.spec.Home) != nil {
			diag = codexDiagSocketGone
		}
		c.n.codices.setRemoteDiag(c.spec.Endpoint, diag)
		return
	}
	socket.SetReadLimit(64 << 20)
	c.mu.Lock()
	c.socket = socket // before any other wait, so a concurrent close() closes it
	c.mu.Unlock()
	c.n.codices.mu.Lock()
	c.n.codices.noteReached(c.spec.Endpoint) // the handshake was accepted: later refusals start a new count
	c.n.codices.mu.Unlock()
	wire := &codexConn{pending: map[int64]chan codexReply{}, ended: c.done}
	wire.writeMessage = func(b []byte) error {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		return socket.Write(ctx, websocket.MessageText, b)
	}
	wire.onMessage = c.message
	c.mu.Lock()
	c.wire = wire
	c.mu.Unlock()
	go func() {
		for {
			_, b, err := socket.Read(c.ctx)
			if err != nil {
				c.close()
				return
			}
			var m codexMessage
			if json.Unmarshal(b, &m) == nil {
				wire.receive(m)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
	var init struct {
		CodexHome  string          `json:"codexHome"`
		UserAgent  json.RawMessage `json:"userAgent"`
		PlatformOs json.RawMessage `json:"platformOs"`
	}
	err = wire.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "persona", "title": "Persona", "version": c.n.Version}, "capabilities": map[string]any{"experimentalApi": true}}, &init)
	cancel()
	if err != nil {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	if init.CodexHome != "" && canonicalCodexHome(init.CodexHome, c.n.home) != c.spec.Home {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHomeMismatch)
		return
	}
	if err = wire.send(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}); err != nil {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	if err = c.refresh(); err != nil {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	c.mu.Lock()
	c.userAgent, c.platformOs = init.UserAgent, init.PlatformOs
	c.ready = true
	c.mu.Unlock()
	c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagNone)
	reached = true
	c.n.notifyCodex()
	go c.loadModels()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		cfg := c.n.codexInventory()
		var rejoin []string
		for id, instance := range cfg.Joined {
			if instance == c.spec.ID {
				rejoin = append(rejoin, id)
			}
		}
		if len(rejoin) > 0 {
			c.enqueueBackgroundJoins(rejoin)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-tick.C:
			if c.refresh() != nil {
				return
			}
		}
	}
}

func (c *codexRemote) close() {
	c.once.Do(func() {
		c.delivery.Lock()
		defer c.delivery.Unlock()
		c.cancel()
		c.mu.Lock()
		c.ready = false
		socket := c.socket
		wire := c.wire
		for _, a := range c.asks {
			a.cancel()
		}
		ids := make([]string, 0, len(c.threads))
		for _, t := range c.threads {
			ids = append(ids, t.publicID)
		}
		c.mu.Unlock()
		c.n.cx.forgetChildApprovals(c, "")
		if wire != nil {
			wire.mu.Lock()
			wire.closed = true
			wire.mu.Unlock()
		}
		close(c.done)
		if socket != nil {
			socket.CloseNow()
		}
		for _, id := range ids {
			c.n.emitDelta(id, "")
		}
		c.n.notifyCodex()
	})
}

func (c *codexRemote) loaded(ctx context.Context) ([]string, error) {
	var ids []string
	cursor := ""
	seen := map[string]bool{}
	for {
		var page struct {
			Data       []string `json:"data"`
			NextCursor *string  `json:"nextCursor"`
		}
		p := map[string]any{"limit": 100}
		if cursor != "" {
			p["cursor"] = cursor
		}
		if err := c.wire.call(ctx, "thread/loaded/list", p, &page); err != nil {
			return nil, err
		}
		ids = append(ids, page.Data...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		cursor = *page.NextCursor
		if seen[cursor] {
			return nil, errors.New("app-server 返回重复的分页游标")
		}
		seen[cursor] = true
	}
	c.noteLoaded(ids, time.Now())
	return ids, nil
}

func (c *codexRemote) noteLoaded(ids []string, at time.Time) {
	set := make(map[string]bool, len(ids))
	for _, raw := range ids {
		set[raw] = true
	}
	c.mu.Lock()
	c.loadedSet = set
	c.loadedAt = at
	c.mu.Unlock()
}

// loadedShared returns the loaded thread ID set for this app-server, coalescing concurrent callers into one
// paginated thread/loaded/list query and reusing a recent snapshot for background joins (fresh=false) (#13578).
func (c *codexRemote) loadedShared(ctx context.Context, fresh bool) (map[string]bool, error) {
	c.mu.Lock()
	if !fresh && c.loadedSet != nil && time.Since(c.loadedAt) < codexLoadedCacheTTL {
		set := c.loadedSet
		c.mu.Unlock()
		return set, nil
	}
	if f := c.loadedActive; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.set, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &codexLoadedFlight{done: make(chan struct{})}
	c.loadedActive = f
	c.mu.Unlock()

	go func() {
		lctx, cancel := context.WithTimeout(c.ctx, codexRefreshWait)
		ids, err := c.loaded(lctx)
		cancel()
		var set map[string]bool
		if err == nil {
			set = make(map[string]bool, len(ids))
			for _, raw := range ids {
				set[raw] = true
			}
		}
		f.set, f.err = set, err
		c.mu.Lock()
		if c.loadedActive == f {
			c.loadedActive = nil
		}
		c.mu.Unlock()
		close(f.done)
	}()

	select {
	case <-f.done:
		return f.set, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// enqueueBackgroundJoins runs background thread joins for this app-server with bounded concurrency (#13578).
func (c *codexRemote) enqueueBackgroundJoins(ids []string) {
	if c == nil || len(ids) == 0 || c.ctx.Err() != nil {
		return
	}
	c.joinMu.Lock()
	if c.joinBook == nil {
		c.joinBook = codexdaemon.NewJoinQueue(max(codexdaemon.JoinConcurrency, 1))
	}
	start := c.joinBook.Enqueue(ids)
	c.joinMu.Unlock()
	for range start {
		go c.backgroundJoinWorker()
	}
}

func (c *codexRemote) backgroundJoinWorker() {
	defer func() {
		c.joinMu.Lock()
		c.joinBook.Finish()
		c.joinMu.Unlock()
	}()
	for {
		if c.ctx.Err() != nil {
			return
		}
		c.joinMu.Lock()
		id, ok := c.joinBook.Pop()
		c.joinMu.Unlock()
		if !ok {
			return
		}

		owner, t, err := c.n.codexOwner(id)
		if err != nil || owner != c || t.joined || !c.n.cx.startJoin(id) {
			continue
		}
		jctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		err = c.join(jctx, id, false)
		cancel()
		c.n.cx.endJoin(id, err)
		if err != nil {
			if c.ctx.Err() == nil {
				c.n.logf("codex %s: joining it on app-server %s failed, it stays on the terminal: %v", id, c.spec.ID, err)
			}
			continue
		}
		c.n.logf("codex %s: joined on app-server %s", id, c.spec.ID)
	}
}

type remoteThreadStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags"`
}

func (s remoteThreadStatus) sessionStatus() string {
	return codexdaemon.SessionStatus(s.Type, s.ActiveFlags)
}

type remoteThreadData struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Model          string          `json:"model"`
	Effort         string          `json:"reasoningEffort"` // configured now; null (unset) reads as ""
	Preview        string          `json:"preview"`
	Cwd            string          `json:"cwd"`
	Path           string          `json:"path"`
	HistoryMode    string          `json:"historyMode"`
	ParentThreadID string          `json:"parentThreadId"`
	Ephemeral      bool            `json:"ephemeral"`
	Source         json.RawMessage `json:"source"`
	Turns          []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"turns"`
	Status remoteThreadStatus `json:"status"`
}

func (d remoteThreadData) parentThread() string {
	if d.ParentThreadID != "" {
		return d.ParentThreadID
	}
	if parent, _, sub := codexSourceObject(d.Source); sub {
		return firstNonEmpty(parent, "parent-managed")
	}
	return ""
}

func (c *codexRemote) refresh() error {
	snapshot := time.Now()
	c.mu.Lock()
	wait, budget := cmp.Or(c.readWait, codexReadWait), cmp.Or(c.refreshWait, codexRefreshWait)
	c.refreshSeq++
	snapSeq := c.refreshSeq
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, budget)
	defer cancel()
	ids, err := c.loaded(ctx)
	if err != nil {
		return err
	}
	seenRevision := map[string]uint64{}
	next := map[string]remoteThread{}
	known := map[string]remoteThread{}
	var reads []string
	waiting, ephemeral := 0, 0
	now := time.Now()
	c.mu.Lock()
	for _, raw := range ids {
		if _, dup := known[raw]; dup || !validID(raw) {
			continue
		}
		t := c.threads[raw]
		if _, discarded := c.discardedStarts[raw]; discarded {
			known[raw] = remoteThread{}
			continue
		}
		seenRevision[raw] = t.revision
		if t.provisional {
			// Keep provisional coldResume state out of refresh's server-confirmed copy so a rolled-back
			// provisional thread is never resurrected as provisional or joined.
			t.provisional = false
			t.joined = false
			t.pinnedSeq = 0
			t.ready = nil
		}
		known[raw] = t
		if c.seen[raw].ephemeral {
			// Read once and found to be the app-server's own background job: never a session, so not read again
			// while it stays loaded.
			ephemeral++
			continue
		}
		if b, ok := c.slow[raw]; ok && now.Sub(b.at) < codexRetryWait(b.fails)-codexRetrySlack {
			// Timed out lately: keep the last copy until its next read is due.
			if t.id != "" {
				next[raw] = t
			}
			waiting++
			continue
		}
		reads = append(reads, raw)
	}
	c.readOrder(reads)
	c.mu.Unlock()
	type read struct {
		data remoteThreadData
		err  error
		// cut: not asked, or not answered before the refresh's own time ran out; says nothing about the thread.
		cut bool
		// asked: its thread/read went out, answered or not.
		asked bool
	}
	results := make([]read, len(reads))
	for i := range results {
		results[i].cut = true
	}
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(codexReadWorkers, len(reads)) {
		wg.Go(func() {
			for i := range work {
				if ctx.Err() != nil {
					continue
				}
				var reply struct {
					Thread remoteThreadData `json:"thread"`
				}
				rctx, rcancel := context.WithTimeout(ctx, wait)
				err := c.wire.call(rctx, "thread/read", map[string]any{"threadId": reads[i], "includeTurns": false}, &reply)
				rcancel()
				results[i] = read{data: reply.Thread, err: err, cut: err != nil && ctx.Err() != nil, asked: true}
			}
		})
	}
dispatch:
	for i := range reads {
		select {
		case work <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(work)
	wg.Wait()
	// Backoff counts from when the reads ended: a refresh that waited out a slow read is followed by the next at once.
	ended := time.Now()
	failed, cut, timedOut, settled := 0, 0, map[string]bool{}, map[string]bool{}
	// readEnded, readCut: its thread/read went out and ended on its own, or went out and the refresh's time ran out
	// first (codexSeen).
	readEnded, readCut, found := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var firstErr error
	for i, raw := range reads {
		t := known[raw]
		r := results[i]
		readEnded[raw], readCut[raw] = r.asked && !r.cut, r.asked && r.cut
		if r.cut || r.err != nil {
			// Still loaded, just not read this time (a slow or failed call): keep the last copy and its asks.
			if r.cut {
				cut++
			} else {
				if failed == 0 {
					firstErr = r.err
				}
				failed++
				timedOut[raw] = errors.Is(r.err, context.DeadlineExceeded)
				settled[raw] = !timedOut[raw]
			}
			if t.id != "" {
				next[raw] = t
			}
			continue
		}
		settled[raw] = true
		d := r.data
		// Ephemeral threads are Codex's own background jobs (a title, say): no rollout, never resumable, and they stay
		// loaded as "active" after they finish. Not a conversation, so not a session; and since a thread is ephemeral
		// or not from its creation, not read again while it stays loaded (codexSeen).
		if d.ID == raw && d.Ephemeral {
			found[raw] = true
		}
		if d.ID != raw || d.Status.Type == "notLoaded" || d.Ephemeral {
			continue
		}
		path := rolloutPath(c.spec.Home, raw)
		c.mu.Lock()
		if _, discarded := c.discardedStarts[raw]; discarded {
			c.mu.Unlock()
			continue
		}
		public := c.n.registerCodex(c.spec.Home, raw, path)
		c.mu.Unlock()
		t.id, t.publicID, t.title, t.cwd = raw, public, firstNonEmpty(d.Name, d.Preview), stripWinExtendedPath(d.Cwd)
		t.path = stripWinExtendedPath(d.Path)
		if d.Model != "" { // an app-server that reports a thread's settings (older ones do not: keep what join said)
			t.model, t.effort = d.Model, d.Effort
		}
		t.parent = d.parentThread()
		if t.parent != "" && validID(t.parent) {
			// Keep the raw thread ID: decorateCodexSession maps ancestry to public IDs once.
			c.n.registerCodex(c.spec.Home, t.parent, "")
		}
		if t.files == nil {
			t.files = map[string][]string{}
		}
		t.status = d.Status.sessionStatus()
		if d.Status.Type == "active" {
			t.archived = false
			t.interrupted = false
		} else {
			t.turn = ""
			t.partial = ""
			t.buffer = nil
			if t.archived && t.status == proto.StatusDone {
				t.status = proto.StatusIdle
			}
		}
		for _, turn := range d.Turns {
			if turn.Status == "inProgress" && turn.ID != t.ended {
				t.turn = turn.ID
			}
		}
		if len(d.Turns) > 0 && t.turn == "" && d.Status.Type != "active" {
			t.interrupted = d.Turns[len(d.Turns)-1].Status == "interrupted"
		}
		next[raw] = t
	}
	if failed > 0 || cut > 0 {
		timeouts := 0
		for _, ok := range timedOut {
			if ok {
				timeouts++
			}
		}
		c.n.logf("codex %s: thread/read failed for %d of %d threads (%d timed out, %d not read in time, %d waiting after a timeout, %d ephemeral skipped): %v", c.spec.ID, failed, len(reads), timeouts, cut, waiting, ephemeral, cmp.Or(firstErr, ctx.Err()))
	}
	c.mu.Lock()
	for raw, at := range c.discardedStarts {
		delete(next, raw)
		if _, listed := known[raw]; !listed && snapshot.Sub(at) > budget {
			delete(c.discardedStarts, raw)
		}
	}
	slow := map[string]codexSlowRetry{}
	seen := make(map[string]codexSeen, len(known))
	for raw := range known { // threads no longer loaded are forgotten
		if b, ok := c.slow[raw]; timedOut[raw] {
			b.at, b.fails = ended, b.fails+1
			slow[raw] = b
		} else if ok && !settled[raw] {
			slow[raw] = b // still waiting, or its read was cut short
		}
		s := c.seen[raw]
		s.ephemeral = s.ephemeral || found[raw]
		// A refresh that ran alongside may have asked later: keep its stamp.
		if readEnded[raw] && s.read.Before(now) {
			s.read = now
		}
		if readCut[raw] && s.cut.Before(now) {
			s.cut = now
		}
		seen[raw] = s
	}
	c.slow, c.seen = slow, seen
	// Preserve events that arrived during metadata RPCs; metadata never overwrites a joined thread's current turn.
	for raw, t := range next {
		if old, ok := c.threads[raw]; ok {
			t.personaTurn, t.startingPersonaTurn, t.externalTurn = old.personaTurn, old.startingPersonaTurn, old.externalTurn
			t.plan = old.plan
			t.checklist = old.checklist
			if old.revision != seenRevision[raw] || old.provisional {
				t.joined, t.archived, t.turn, t.partial, t.files, t.status, t.revision, t.buffer, t.lastDelta = old.joined, old.archived, old.turn, old.partial, old.files, old.status, old.revision, old.buffer, old.lastDelta
				t.failure, t.failureKind, t.ended, t.interrupted = old.failure, old.failureKind, old.ended, old.interrupted
				t.serviceTier, t.serviceTierRevision = old.serviceTier, old.serviceTierRevision
				t.model, t.effort = old.model, old.effort // an effort just set (codex_effort.go) over a read from before it
				t.path, t.title = old.path, old.title
				t.provisional, t.pinnedSeq, t.ready = old.provisional, old.pinnedSeq, old.ready
			}
			if old.status == proto.StatusBlocked && t.turn != "" && t.turn == old.turn {
				t.status = proto.StatusBlocked
			}
		} else if t.provisional || t.joined || t.ready != nil {
			// A provisional pre-registration rolled back while this refresh was in flight: keep only the
			// server-confirmed loaded thread as non-provisional and unjoined.
			t.provisional = false
			t.joined = false
			t.pinnedSeq = 0
			t.ready = nil
		}
		if t.status == proto.StatusWorking || t.status == proto.StatusBlocked {
			if !t.startingPersonaTurn && (t.personaTurn == "" || (t.turn != "" && t.turn != t.personaTurn)) {
				t.externalTurn = true
			}
		} else {
			t.externalTurn = false
			t.personaTurn = ""
		}
		next[raw] = t
	}
	// A local start after this snapshot owns the first turn and its settings. A cold resume also
	// stays in the registry when an older loaded list omits it or the resume is still provisional.
	for raw, old := range c.threads {
		_, listed := next[raw]
		if old.created.After(snapshot) || (!listed && (old.provisional || old.pinnedSeq > snapSeq)) {
			next[raw] = old
		}
	}
	for _, a := range c.asks {
		if t, ok := next[a.thread]; ok {
			t.status = proto.StatusBlocked
			next[a.thread] = t
		} else {
			a.cancel()
		}
	}
	var gone []remoteThread
	for raw, t := range c.threads {
		if _, ok := next[raw]; !ok {
			t.plan.stop()
			gone = append(gone, t)
		}
	}
	c.threads = next
	c.mu.Unlock()
	for _, t := range gone { // no longer loaded: an effort still waiting for its next turn is not for a later one
		c.n.dropCodexPending(t.publicID, c.generation, t.id)
	}
	return nil
}

// readOrder builds each read's busy/read/cut facts under c.mu and delegates
// the stable ordering to codexdaemon.SortReadOrder (W9-A5a). Callers hold c.mu.
func (c *codexRemote) readOrder(reads []string) {
	facts := make(map[string]codexdaemon.ReadFact, len(reads))
	for _, raw := range reads {
		t := c.threads[raw]
		se := c.seen[raw]
		facts[raw] = codexdaemon.ReadFact{
			Busy: t.status == proto.StatusWorking || t.status == proto.StatusBlocked,
			Read: se.read,
			Cut:  se.cut,
		}
	}
	codexdaemon.SortReadOrder(reads, facts)
}

// ownerQueueControls are a thread's queue controls under its connected app-server owner: Edit and Delete withdraw a
// queued submission for a top-level thread (#25130); Send now is enabled only when idle after an interrupted turn,
// where Codex pauses auto-drain until thread/queue/start resumes it (#34268).
func ownerQueueControls(c *codexRemote, t remoteThread) (edit, sendNow *bool) {
	e, s := codexdaemon.OwnerQueueControls(
		c.wire != nil, t.parent == "", t.interrupted, t.turn == "",
		t.status == proto.StatusWorking, t.status == proto.StatusBlocked)
	return proto.Bool(e), proto.Bool(s)
}

func (n *Node) codexOwner(id string) (*codexRemote, remoteThread, error) {
	if n.codexBlocked(id) {
		return nil, remoteThread{}, errors.New("会话 ID 与另一来源重复，不能判断操作目标")
	}
	src, known := n.codexSource(id)
	if !known {
		return nil, remoteThread{}, errCodexNoOwner
	}
	return n.codexSourceOwner(src)
}

func (n *Node) codexSourceOwner(src codexSource) (*codexRemote, remoteThread, error) {
	n.codices.mu.Lock()
	var remotes []*codexRemote
	for _, c := range n.codices.remotes {
		remotes = append(remotes, c)
	}
	n.codices.mu.Unlock()
	var owner *codexRemote
	var thread remoteThread
	var facts []codexdaemon.RemoteOwnerFact
	var qualifying []*codexRemote
	for _, c := range remotes {
		if c.spec.Home != src.home {
			continue
		}
		c.mu.Lock()
		t, ok := c.threads[src.thread]
		ready := c.ready
		provisional := t.provisional
		// c.wire is published under c.mu in run(); snapshot it under the same lock so the fact cannot race startup.
		hasWire := c.wire != nil
		c.mu.Unlock()
		facts = append(facts, codexdaemon.NewRemoteOwnerFact(c.spec.ID, src.home, ok, ready, ready && hasWire, provisional, false))
		if ready && ok && !provisional {
			qualifying = append(qualifying, c)
			if owner == nil {
				owner, thread = c, t
			}
		}
	}
	// The ambiguity/none decision is the codexdaemon owner-lookup rule (W9-A5a).
	selection, _ := codexdaemon.SelectThreadOwner(src.home, src.thread, facts)
	switch selection {
	case codexdaemon.OwnerAmbiguous:
		return nil, remoteThread{}, errCodexMultipleOwners
	case codexdaemon.OwnerNone:
		return nil, remoteThread{}, errCodexNoOwner
	}
	if len(qualifying) != 1 {
		return nil, remoteThread{}, errCodexNoOwner
	}
	return owner, thread, nil
}

// codexSharedRemote returns an unambiguous ready shared app-server connection for home, preferring the official
// control socket when multiple instances exist. Returns nil when none is connected or selection is ambiguous.
func (n *Node) codexSharedRemote(home string) *codexRemote {
	return n.codexSharedRemoteIn(home, nil)
}

// codexSharedRemoteIn is codexSharedRemote sharing the list pass's canonicalized home path.
func (n *Node) codexSharedRemoteIn(home string, pass *codexListPass) *codexRemote {
	if n == nil || n.codices == nil || home == "" {
		return nil
	}
	home = canonicalCodexHomeIn(home, n.home, pass)
	if home == "" {
		return nil
	}
	controlEndpoint := codexhome.ControlEndpoint(home)
	n.codices.mu.Lock()
	var candidates []*codexRemote
	for _, c := range n.codices.remotes {
		if c.spec.Home == home {
			candidates = append(candidates, c)
		}
	}
	n.codices.mu.Unlock()
	facts := make([]codexdaemon.RemoteOwnerFact, 0, len(candidates))
	byID := map[string]*codexRemote{}
	for _, c := range candidates {
		c.mu.Lock()
		ok := c.ready && c.wire != nil
		c.mu.Unlock()
		id := c.spec.ID
		byID[id] = c
		facts = append(facts, codexdaemon.NewRemoteOwnerFact(id, home, false, ok, ok, false, c.spec.Endpoint == controlEndpoint))
	}
	selection, id := codexdaemon.SelectSharedRemote(home, facts)
	if selection == codexdaemon.OwnerOne {
		return byID[id]
	}
	return nil
}

// coldResume explicitly loads and subscribes an idle history thread on this shared app-server after the caller
// verified no live writer or active writer lock holds it. Never called during session listing.
func (c *codexRemote) coldResume(ctx context.Context, id string, src codexSource, cwd string) error {
	defer c.joins.Take(id)()
	c.mu.Lock()
	ready, wire := c.ready, c.wire
	existing, loaded := c.threads[src.thread]
	c.mu.Unlock()
	if !ready || wire == nil {
		return takeoverRefusal("shared_unavailable")
	}
	if owner, _, err := c.n.codexOwner(id); err == nil && owner != c {
		return takeoverRefusal("writer_busy")
	} else if err != nil && !errors.Is(err, errCodexNoOwner) {
		return err
	}
	if loaded && !existing.provisional && existing.joined {
		return nil
	}
	// Pre-register the subscription before thread/resume so immediate approval requests and turn events emitted
	// before the RPC returns are received instead of dropped, and concurrent refreshes cannot erase it.
	var readyCh chan struct{}
	c.mu.Lock()
	c.refreshSeq++
	preSeq := c.refreshSeq
	wasLoaded := false
	if cur, ok := c.threads[src.thread]; ok {
		wasLoaded = !cur.provisional
		cur.joined = true
		cur.pinnedSeq = preSeq
		cur.revision++
		if cur.files == nil {
			cur.files = map[string][]string{}
		}
		c.threads[src.thread] = cur
	} else {
		readyCh = make(chan struct{})
		c.threads[src.thread] = remoteThread{
			id:          src.thread,
			publicID:    id,
			cwd:         cwd,
			path:        src.path,
			status:      proto.StatusDone,
			joined:      true,
			provisional: true,
			ready:       readyCh,
			pinnedSeq:   preSeq,
			revision:    1,
			files:       map[string][]string{},
		}
	}
	preRev := c.threads[src.thread].revision
	c.mu.Unlock()

	var readyOnce sync.Once
	closeReady := func() {
		if readyCh != nil {
			readyOnce.Do(func() { close(readyCh) })
		}
	}

	rollback := func() {
		var cancelAsks []*remoteAsk
		c.mu.Lock()
		if cur, ok := c.threads[src.thread]; ok {
			if cur.provisional || !wasLoaded {
				delete(c.threads, src.thread)
			} else {
				cur.joined = false
				cur.ready = nil
				cur.revision++
				c.threads[src.thread] = cur
			}
		}
		for key, ask := range c.asks {
			if ask.thread == src.thread {
				delete(c.asks, key)
				cancelAsks = append(cancelAsks, ask)
			}
		}
		c.mu.Unlock()
		for _, ask := range cancelAsks {
			if c.n.peer != nil {
				_ = c.n.peer.Notify("interaction.dismiss", map[string]any{"id": ask.interaction})
			}
			ask.cancel()
		}
		closeReady()
	}

	var reply struct {
		Thread      remoteThreadData `json:"thread"`
		Model       string           `json:"model"`
		Effort      string           `json:"reasoningEffort"`
		ServiceTier json.RawMessage  `json:"serviceTier"`
	}
	if err := wire.call(ctx, "thread/resume", map[string]any{"threadId": src.thread, "excludeTurns": true}, &reply); err != nil {
		rollback()
		if codexWriterConflict(err) != nil {
			return takeoverRefusal("writer_busy")
		}
		return err
	}
	if reply.Thread.ID != src.thread {
		rollback()
		return errors.New("app-server 接入返回了不同的会话")
	}
	d := reply.Thread
	c.mu.Lock()
	c.refreshSeq++
	doneSeq := c.refreshSeq
	t := c.threads[src.thread]
	eventsArrived := t.revision != preRev
	t.id = src.thread
	t.publicID = id
	t.joined = true
	t.provisional = false
	t.ready = nil
	t.pinnedSeq = doneSeq
	if title := firstNonEmpty(d.Name, d.Preview); title != "" {
		t.title = title
	}
	if threadCwd := stripWinExtendedPath(d.Cwd); threadCwd != "" {
		t.cwd = threadCwd
	} else if t.cwd == "" {
		t.cwd = stripWinExtendedPath(cwd)
	}
	t.path = firstNonEmpty(stripWinExtendedPath(d.Path), t.path, src.path)
	if m := firstNonEmpty(reply.Model, d.Model); m != "" && (!eventsArrived || t.model == "") {
		t.model, t.effort = m, firstNonEmpty(reply.Effort, d.Effort)
	}
	if tier := codexServiceTier(reply.ServiceTier); tier != "" && t.serviceTier == "" {
		t.serviceTier = tier
		t.serviceTierRevision++
	}
	if t.files == nil {
		t.files = map[string][]string{}
	}
	if !eventsArrived {
		t.status = proto.StatusDone
		if d.Status.Type == "active" {
			t.status = proto.StatusWorking
		}
		if slices.Contains(d.Status.ActiveFlags, "waitingOnApproval") || slices.Contains(d.Status.ActiveFlags, "waitingOnUserInput") {
			t.status = proto.StatusBlocked
		}
	}
	for _, turn := range d.Turns {
		if turn.Status == "inProgress" && turn.ID != t.ended && t.turn == "" {
			t.turn = turn.ID
		}
	}
	if len(d.Turns) > 0 && t.turn == "" && d.Status.Type != "active" {
		t.interrupted = d.Turns[len(d.Turns)-1].Status == "interrupted"
	}
	if t.status == proto.StatusWorking || t.status == proto.StatusBlocked {
		if !t.startingPersonaTurn && (t.personaTurn == "" || (t.turn != "" && t.turn != t.personaTurn)) {
			t.externalTurn = true
		}
	} else {
		t.externalTurn = false
		t.personaTurn = ""
	}
	t.revision++
	c.threads[src.thread] = t
	c.mu.Unlock()
	c.n.cx.forgetChildApprovals(c, id)
	closeReady()
	c.n.codices.mu.Lock()
	if c.n.codices.config.Joined == nil {
		c.n.codices.config.Joined = map[string]string{}
	}
	c.n.codices.config.Joined[id] = c.spec.ID
	c.n.codices.mu.Unlock()
	c.n.rememberCodex()
	c.n.notifyCodex()
	return nil
}

func (c *codexRemote) join(ctx context.Context, id string, remember bool) error {
	defer c.joins.Take(id)()
	owner, t, err := c.n.codexOwnerCtx(ctx, id)
	if err != nil || owner != c {
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) {
				return re
			}
		}
		return refusal("codex_read_only", "无法确定原 app-server，未接入", nil)
	}
	if t.parent != "" && remember {
		return refusal("codex_read_only", "这个子 Agent 由父 Agent 驱动", nil)
	}
	if t.joined {
		return nil
	}
	loadedSet, err := c.loadedShared(ctx, remember)
	if err != nil || !loadedSet[t.id] {
		return refusal("codex_read_only", "会话已不在原 app-server 中运行，未恢复或新建会话", nil)
	}
	// Subscribe to the loaded thread with its existing runtime configuration.
	var reply struct {
		Thread      remoteThreadData `json:"thread"`
		Model       string           `json:"model"`
		Effort      string           `json:"reasoningEffort"`
		ServiceTier json.RawMessage  `json:"serviceTier"`
	}
	c.mu.Lock()
	joining := c.threads[t.id]
	joining.joined = true
	joining.revision++
	c.threads[t.id] = joining
	c.mu.Unlock()
	if err = c.wire.call(ctx, "thread/resume", map[string]any{"threadId": t.id, "excludeTurns": true}, &reply); err != nil {
		c.mu.Lock()
		joining = c.threads[t.id]
		joining.joined = false
		joining.revision++
		c.threads[t.id] = joining
		for key, ask := range c.asks {
			if ask.thread == t.id {
				delete(c.asks, key)
				ask.cancel()
			}
		}
		c.mu.Unlock()
		return err
	}
	if reply.Thread.ID != t.id {
		return errors.New("app-server 接入返回了不同的会话")
	}
	c.mu.Lock()
	current, ok := c.threads[t.id]
	if ok {
		current.joined = true
		if tier := codexServiceTier(reply.ServiceTier); tier != "" && current.serviceTier == "" {
			current.serviceTier = tier
			current.serviceTierRevision++
		}
		current.revision++
		if threadPath := stripWinExtendedPath(reply.Thread.Path); threadPath != "" {
			current.path = threadPath
		}
		if m := firstNonEmpty(reply.Model, reply.Thread.Model); m != "" {
			current.model, current.effort = m, firstNonEmpty(reply.Effort, reply.Thread.Effort)
		}
		for _, turn := range reply.Thread.Turns {
			if turn.Status == "inProgress" && turn.ID != current.ended {
				current.turn = turn.ID
			}
		}
		if len(reply.Thread.Turns) > 0 && current.turn == "" && reply.Thread.Status.Type != "active" {
			current.interrupted = reply.Thread.Turns[len(reply.Thread.Turns)-1].Status == "interrupted"
		}
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	if ok {
		c.n.cx.forgetChildApprovals(c, id)
	}
	if remember && ok {
		c.n.codices.mu.Lock()
		c.n.codices.config.Joined[id] = c.spec.ID
		c.n.codices.mu.Unlock()
		c.n.rememberCodex()
	}
	c.n.notifyCodex()
	return nil
}

func (n *Node) attachCodex(ctx context.Context, id string) error {
	defer n.execution().Writes().Take(id)()
	c, _, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	return c.join(ctx, id, true)
}

func (c *codexRemote) hasThreadAsk(thread string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ask := range c.asks {
		if ask.thread == thread {
			return true
		}
	}
	return false
}

func (c *codexConn) queueInput(ctx context.Context, thread string, input []map[string]any) error {
	clientID, _ := ctx.Value(sendTraceKey{}).(string)
	if clientID == "" {
		clientID = newUUID()
	}
	params := map[string]any{"threadId": thread, "input": input, "clientUserMessageId": clientID}
	var ack struct {
		QueuedSubmission struct {
			ID string `json:"id"`
		} `json:"queuedSubmission"`
	}
	err := c.call(ctx, "thread/queue/add", params, &ack)
	var rejected *codexError
	if errors.As(err, &rejected) {
		return rejected
	}
	if err != nil {
		return uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" {
		return uncertain(errors.New("Codex returned no queued message receipt"))
	}
	markSendQueued(ctx)
	return nil
}

// Only an explicit rejection because the turn ended permits turn/start.
// A lost steer response could follow a successful delivery.
func codexNoActiveTurn(err error) bool {
	var re *codexError
	return errors.As(err, &re) && codexdaemon.NoActiveTurn(re.Code, re.Message)
}

func codexSendError(err error) error {
	var re *codexError
	if conflict := codexWriterConflict(err); conflict != nil {
		return conflict
	}
	if errors.As(err, &re) {
		if re.Code == -32601 || re.Code == -32602 {
			return refusal("codex_refused", re.Error(), nil)
		}
		return uncertain(re)
	}
	return uncertain(err)
}

type codexInputOptions struct {
	steer   bool
	literal bool // a card answer never selects skills
}

func (n *Node) sendCodex(ctx context.Context, id, text string, images []proto.Image) error {
	return n.sendCodexInput(ctx, id, text, images, codexInputOptions{})
}

// A question answer belongs to the current turn, not a new turn behind it.
// Use the protocol directly; never type into the app-server client's composer.
func (n *Node) sendCodexInterjection(ctx context.Context, id, text string) error {
	return n.sendCodexInput(ctx, id, text, nil, codexInputOptions{steer: true, literal: true})
}

func (n *Node) sendCodexInput(ctx context.Context, id, text string, images []proto.Image, opts codexInputOptions) error {
	decision, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	selectionText := text
	if opts.literal {
		selectionText = ""
	} // a question answer is literal data, not a skill selection
	selected, err := n.sessionSelectedSkills(ctx, id, selectionText)
	if err != nil {
		return err
	}
	c, t, err := n.codexOwnerCtx(ctx, id)
	if planDecision && (err != nil || decision.owner != c || !t.joined) {
		return errCodexPlanSuperseded
	}
	if !planDecision && errors.Is(err, errCodexNoOwner) {
		if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
			return n.sendCodexDesktopFollowup(ctx, id, src, text, images, opts.steer && !opts.literal)
		}
	}
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	if err = c.join(ctx, id, true); err != nil {
		if conflict := codexWriterConflict(err); conflict != nil {
			return conflict
		}
		return refusal("codex_read_only", err.Error(), nil)
	}
	if codexCompactCommand(text, images) { // Codex's own command, not words for the model (codex_remote_compact.go)
		return n.compactCodex(ctx, id)
	}
	if len(selected) > 0 {
		selected, err = n.sessionSelectedSkills(ctx, id, text)
		if err != nil {
			return err
		}
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}
	input := []map[string]any{}
	for _, skill := range selected {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	if text != "" {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	for _, p := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	previous := c
	c, t, err = n.codexOwnerCtx(ctx, id)
	if planDecision && (err != nil || decision.owner != c) {
		return errCodexPlanSuperseded
	}
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	if len(selected) > 0 && c != previous {
		return skillSelectionError(assistantskills.ErrReference)
	}
	params := map[string]any{"threadId": t.id, "input": input}
	if t.status == proto.StatusWorking || t.status == proto.StatusBlocked {
		if planDecision {
			return errCodexPlanSuperseded
		}
		if _, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a {
			return a2aBusy()
		}
		blocked := !opts.literal && (t.status == proto.StatusBlocked || t.plan != nil || c.hasThreadAsk(t.id) || n.steerBlocked(id))
		if !opts.steer || blocked {
			err := c.wire.queueInput(ctx, t.id, input)
			if err == nil {
				if clientID, _ := ctx.Value(sendTraceKey{}).(string); clientID != "" {
					n.noteCodexQueued(id, c.spec.Home, t.id, clientID, codexqueue.SourceWire)
				}
				n.appendCodexQueueText(t.id, text)
				n.refreshCodexQueueFromWire(c, t.id)
				n.notifyCodex()
				return nil
			}
			var rejected *codexError
			if !errors.As(err, &rejected) {
				return err
			}
			// Only legacy sends without a waiting card can fall back to
			// steer on servers that lack the queue method.
			if blocked || explicitQueue(ctx) {
				return refusal("codex_refused", rejected.Error(), nil)
			}
		}
		if t.turn == "" {
			t.turn = c.activeTurn(ctx, t.id) // a turn already running when Persona joined (codex_daemon.go)
		}
		if t.turn == "" {
			return refusal("codex_busy", "这个轮次仍在运行，但尚未收到轮次标识：稍后再发", nil)
		}
		params["expectedTurnId"] = t.turn
		err = c.wire.call(ctx, "turn/steer", params, nil)
		if err == nil {
			n.notifyCodex()
			return nil
		}
		if !codexNoActiveTurn(err) || opts.literal {
			return codexSendError(err)
		}
		delete(params, "expectedTurnId")
	}
	// Model and/or effort the phone chose that its app-server could not take on its own (codex_effort.go): a turn
	// takes them for itself and the turns after; a steer cannot, so they wait for the next turn.
	pModel, pEffort := n.codexPendingTurn(id, c, t)
	if pModel != "" {
		params["model"] = pModel
	}
	if pEffort != "" {
		params["effort"] = pEffort
	}
	var reply struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	leavingPlan := false
	if planDecision {
		current, err := c.verifyPlan(ctx, t, decision.plan)
		if err != nil {
			return err
		}
		if decision.afterMode != "" {
			model := firstNonEmpty(pModel, current.Model, t.model)
			effort := firstNonEmpty(pEffort, current.Effort, t.effort)
			if model == "" {
				path := firstNonEmpty(stripWinExtendedPath(current.Path), t.path)
				if st, err := os.Stat(path); err == nil {
					meta := n.metaNow(path, st)
					model, effort = meta.model, firstNonEmpty(effort, meta.effort)
				}
				if model == "" {
					return errors.New("Codex did not report the plan's model")
				}
			}
			if levels := c.efforts(model); len(levels) == 0 || (effort != "" && !slices.Contains(levels, effort)) {
				effort = ""
			}
			settings := map[string]string{"model": model}
			if effort != "" {
				settings["reasoning_effort"] = effort
			}
			params["collaborationMode"] = map[string]any{"mode": "default", "settings": settings}
			st, _ := n.state.get(id)
			leavingPlan = codexModeIsReadOnly(st.AppMode)
			if leavingPlan || decision.afterMode != "default" {
				approval, _ := codexPolicy(decision.afterMode)
				if leavingPlan && (decision.afterMode == "default" || decision.afterMode == "acceptEdits") {
					approval = "on-request"
				}
				params["approvalPolicy"], params["sandboxPolicy"] = approval, codexSandboxPolicy(decision.afterMode, "")
			}
		}
	}
	if (!planDecision || decision.afterMode == "") && n.state != nil {
		if st, ok := n.state.get(id); ok && codexModeIsReadOnly(st.AppMode) {
			spec := codexPolicySpec(st.AppMode)
			params["approvalPolicy"], params["sandboxPolicy"] = spec.approval, spec.sandboxPolicy("")
		}
	}
	c.mu.Lock()
	cur := c.threads[t.id]
	if planDecision {
		if !c.planCurrent(cur, decision.plan) || ctx.Err() != nil {
			c.mu.Unlock()
			return errCodexPlanSuperseded
		}
		cur.plan = nil // this decision's own turn should not cancel its in-flight reply
	}
	cur.startingPersonaTurn = true
	c.threads[t.id] = cur
	c.mu.Unlock()
	err = c.wire.call(ctx, "turn/start", params, &reply)
	if err == nil && planDecision && reply.Turn.ID == "" {
		err = errors.New("Codex returned no turn ID for the plan continuation")
	}
	var re *codexError
	if errors.As(err, &re) && (pModel != "" || pEffort != "") {
		// Codex refused a turn that carried the choice: drop it, so it does not fail every message after this one.
		n.dropCodexPending(id, c.generation, t.id)
	}
	if err != nil {
		c.mu.Lock()
		cur := c.threads[t.id]
		cur.startingPersonaTurn = false
		c.threads[t.id] = cur
		c.mu.Unlock()
		return codexSendError(err)
	}
	if leavingPlan {
		n.state.update(id, func(st *sessionState) bool {
			if !codexModeIsReadOnly(st.AppMode) {
				return false
			}
			st.AppMode = decision.afterMode
			return true
		})
	}
	if pModel != "" || pEffort != "" {
		n.codexTurnSettingsTaken(id, c, t.id, pModel, pEffort)
	}
	c.mu.Lock()
	t = c.threads[t.id]
	t.startingPersonaTurn = false
	t.externalTurn = false
	t.interrupted = false
	if reply.Turn.ID != "" {
		t.personaTurn = reply.Turn.ID
		t.turn = reply.Turn.ID
		t.status = proto.StatusWorking
		t.revision++
	}
	c.threads[t.id] = t
	c.mu.Unlock()
	n.notifyCodex()
	return nil
}

func (c *codexRemote) activeTurn(ctx context.Context, thread string) string {
	turn, _, _ := c.turnState(ctx, thread)
	return turn
}

// turnState reads the thread's turns once to find an active turn or detect an idle thread whose
// latest turn ended as interrupted (pausing Codex queue auto-drain).
func (c *codexRemote) turnState(ctx context.Context, thread string) (string, bool, bool) {
	var reply struct {
		Thread remoteThreadData `json:"thread"`
	}
	if c.wire.call(ctx, "thread/read", map[string]any{"threadId": thread, "includeTurns": true}, &reply) != nil {
		return "", false, false
	}
	turn := ""
	for _, t := range reply.Thread.Turns {
		if t.Status == "inProgress" {
			turn = t.ID
		}
	}
	hasTurns := len(reply.Thread.Turns) > 0
	interrupted := turn == "" && hasTurns && reply.Thread.Turns[len(reply.Thread.Turns)-1].Status == "interrupted"
	c.mu.Lock()
	if t, ok := c.threads[thread]; ok {
		if turn != "" {
			if turn == t.ended {
				turn, interrupted = "", t.interrupted
			} else if t.turn == "" {
				t.turn, t.interrupted = turn, false
				t.revision++
				c.threads[thread] = t
			}
		} else if !hasTurns {
			interrupted = t.interrupted
		} else if t.turn == "" && t.interrupted != interrupted {
			t.interrupted = interrupted
			t.revision++
			c.threads[thread] = t
		}
	}
	c.mu.Unlock()
	return turn, interrupted, true
}

func (n *Node) interruptCodex(ctx context.Context, id string) error {
	defer n.execution().Writes().Take(id)()
	c, t, err := n.codexOwnerCtx(ctx, id)
	if errors.Is(err, errCodexNoOwner) {
		if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
			return n.interruptCodexDesktop(ctx, src)
		}
	}
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	if t.turn == "" && t.parent == "" {
		t.turn = c.activeTurn(ctx, t.id) // a turn already running when Persona joined (codex_daemon.go)
	}
	if t.turn == "" || t.parent != "" {
		return refusal("codex_read_only", "没有可停止的已观察轮次", nil)
	}
	return c.wire.call(ctx, "turn/interrupt", map[string]any{"threadId": t.id, "turnId": t.turn}, nil)
}

// interruptCodexActiveTurn interrupts a running app-server turn without acquiring n.typing.lock, for callers like
// quitAgent that already hold it; returns true when turn/interrupt was sent (#12389).
func (n *Node) interruptCodexActiveTurn(ctx context.Context, id string) bool {
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return false
	}
	c.mu.Lock()
	tid, turn, parent := t.id, t.turn, t.parent
	c.mu.Unlock()
	if tid == "" || parent != "" {
		return false
	}
	ictx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if turn == "" {
		turn = c.activeTurn(ictx, tid)
	}
	if turn == "" {
		return false
	}
	if c.wire.call(ictx, "turn/interrupt", map[string]any{"threadId": tid, "turnId": turn}, nil) != nil {
		return false
	}
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline) && ctx.Err() == nil; {
		c.mu.Lock()
		idle := c.threads[tid].turn == ""
		c.mu.Unlock()
		if idle {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

func (c *codexRemote) message(m codexMessage) {
	if len(m.ID) > 0 {
		c.request(m)
		return
	}
	c.delivery.Lock()
	defer c.delivery.Unlock()
	c.mu.Lock()
	ready := c.ready
	c.mu.Unlock()
	if !ready {
		return
	}
	var ev struct {
		ThreadID  string          `json:"threadId"`
		TurnID    string          `json:"turnId"`
		Delta     string          `json:"delta"`
		RequestID json.RawMessage `json:"requestId"`
		Turn      struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"turn"`
		Item     remoteEventItem `json:"item"`
		Settings struct {
			Model       string          `json:"model"`
			Effort      string          `json:"effort"`
			ServiceTier json.RawMessage `json:"serviceTier"`
		} `json:"threadSettings"`
		Status     remoteThreadStatus `json:"status"`
		ThreadName *string            `json:"threadName"`
	}
	if json.Unmarshal(m.Params, &ev) != nil {
		return
	}
	if m.Method == "serverRequest/resolved" {
		key := codexRequestKey(ev.RequestID)
		c.mu.Lock()
		c.finished[key] = true
		a := c.asks[key]
		if a != nil && a.thread == ev.ThreadID {
			delete(c.asks, key)
		}
		c.mu.Unlock()
		c.n.cx.settleChildApproval(c, codexApprovalRequest{thread: ev.ThreadID, id: key})
		if a != nil && a.thread == ev.ThreadID {
			if c.n.peer != nil {
				_ = c.n.peer.Notify("interaction.dismiss", map[string]any{"id": a.interaction})
			}
			a.cancel()
		}
		return
	}
	c.mu.Lock()
	t, ok := c.threads[ev.ThreadID]
	if !ok {
		c.mu.Unlock()
		return
	}
	delta := ""
	emit := false
	refresh := false
	refreshQueue := false
	if m.Method == "turn/started" || m.Method == "thread/closed" || m.Method == "thread/archived" || m.Method == "thread/reverted" || ev.Item.Type == "userMessage" {
		t.plan.stop()
		t.plan = nil
	}
	switch m.Method {
	case "thread/status/changed":
		t.status = ev.Status.sessionStatus()
		if t.status == proto.StatusWorking || t.status == proto.StatusBlocked {
			t.archived = false
			t.interrupted = false
			if !t.startingPersonaTurn && (t.personaTurn == "" || (t.turn != "" && t.turn != t.personaTurn)) {
				t.externalTurn = true
			}
		} else {
			if t.archived && t.status == proto.StatusDone {
				t.status = proto.StatusIdle
			}
			t.externalTurn = false
			t.personaTurn = ""
			t.startingPersonaTurn = false
		}
		refresh = true
	case "thread/archived":
		t.ended = firstNonEmpty(t.turn, t.ended)
		t.status, t.turn, t.partial, t.buffer = proto.StatusIdle, "", "", nil
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		t.archived = true
		emit, refresh = true, true
	case "thread/unarchived":
		t.archived = false
		refresh = true
	case "thread/closed":
		t.ended = firstNonEmpty(t.turn, t.ended)
		t.status, t.turn, t.partial, t.buffer = proto.StatusDone, "", "", nil
		if t.archived {
			t.status = proto.StatusIdle
		}
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		emit, refresh = true, true
	case "thread/name/updated":
		if ev.ThreadName != nil && *ev.ThreadName != "" {
			t.title = *ev.ThreadName
		}
		refresh = true
	case "thread/queue/changed":
		refresh = true
		refreshQueue = true // project the queue for Web rows (#21867)
	case "turn/plan/updated":
		if !codexChecklistTurn(ev.TurnID, t.turn, t.ended) || !t.checklist.update(m.Params) {
			c.mu.Unlock()
			return
		}
		refresh = true
	case "thread/reverted":
		invalidateCodexPaginated(c.spec.Home)
		t.checklist = codexChecklist{}
		t.partial, t.failure, t.failureKind, t.interrupted = "", "", "", false
		t.buffer = nil
		emit, refresh = true, true
	case "turn/started":
		t.archived = false
		t.interrupted = false
		t.turn = ev.Turn.ID
		t.status = proto.StatusWorking
		if t.startingPersonaTurn || (ev.Turn.ID != "" && ev.Turn.ID == t.personaTurn) {
			t.externalTurn = false
			if ev.Turn.ID != "" {
				t.personaTurn = ev.Turn.ID
			}
		} else {
			t.externalTurn = true
		}
		t.failure, t.failureKind = "", ""
		t.partial = ""
		t.buffer = nil
		emit = true
	case "turn/completed":
		// A turn that began before Persona joined (a resume started with its message, #5598) never had its
		// turn/started here: with no turn known, this is its end, or its live text would stay on the hub.
		if t.turn == ev.Turn.ID || (t.turn == "" && ev.Turn.ID != t.ended) {
			if p := t.plan; p != nil && p.turn == ev.Turn.ID && p.cancel == nil {
				if ev.Turn.Status == "completed" {
					ctx, cancel := context.WithCancel(c.ctx)
					p.cancel = cancel
					go c.confirmPlan(ctx, t, p)
				} else {
					t.plan = nil
				}
			}
			t.turn = ""
			t.ended = ev.Turn.ID
			t.status = proto.StatusDone
			t.externalTurn = false
			t.personaTurn = ""
			t.startingPersonaTurn = false
			t.failure, t.failureKind = "", ""
			t.interrupted = ev.Turn.Status == "interrupted"
			if ev.Turn.Status == "failed" { // interrupted is the user's Esc, no failure
				if t.failure, t.failureKind = transcript.CodexTurnError(ev.Turn.Error); t.failure == "" {
					t.failure = transcript.CodexTurnFailed // failed with no error to say why
				}
			}
			t.partial = ""
			t.buffer = nil
			emit = true
			refresh = true
		}
	case "item/started":
		if ev.Item.Type == "fileChange" {
			var paths []string
			for _, ch := range ev.Item.Changes {
				paths = append(paths, ch.Path)
			}
			t.files[ev.Item.ID] = paths
		}
		if ev.Item.Type == "agentMessage" || ev.Item.Type == "plan" {
			t.partial = ""
			t.buffer = nil
			emit = true
			refresh = true
		}
	case "item/agentMessage/delta", "item/plan/delta":
		if t.buffer == nil {
			t.buffer = &strings.Builder{}
		}
		t.buffer.WriteString(ev.Delta)
		t.partial = t.buffer.String()
		delta = t.partial
		emit = time.Since(t.lastDelta) >= 80*time.Millisecond
		if emit {
			t.lastDelta = time.Now()
		}
	case "thread/settings/updated": // the thread's settings changed: on the computer, or from here (codex_effort.go)
		t.model, t.effort = firstNonEmpty(ev.Settings.Model, t.model), ev.Settings.Effort
		if tier := codexServiceTier(ev.Settings.ServiceTier); tier != "" {
			t.serviceTier = tier
			t.serviceTierRevision++
		}
	case "item/completed":
		if t.joined && !t.provisional && t.parent == "" && ev.Item.Type == "plan" && ev.Item.ID != "" && strings.TrimSpace(ev.Item.Text) != "" {
			key := "plan:" + t.id + ":" + ev.Item.ID
			if !c.finished[key] {
				c.finished[key] = true
				t.plan.stop()
				t.plan = &remotePlan{item: ev.Item.ID, turn: firstNonEmpty(ev.TurnID, t.turn), text: ev.Item.Text}
			}
		}
		delete(t.files, ev.Item.ID)
		refresh = true
		if ev.Item.Type == "agentMessage" || ev.Item.Type == "plan" {
			t.partial = ev.Item.Text
			t.buffer = nil
			delta = t.partial
			emit = true
		}
	}
	t.revision++
	c.threads[ev.ThreadID] = t
	c.mu.Unlock()
	if refreshQueue {
		c.n.refreshCodexQueueFromWire(c, ev.ThreadID)
	}
	if refresh {
		c.refreshWG.Add(1)
		go func() {
			defer c.refreshWG.Done()
			if m.Method == "thread/reverted" {
				_ = c.refresh()
			}
			if f, err := c.n.file(t.publicID); err == nil {
				c.n.refresh(t.publicID, f)
			}
		}()
	}
	if emit {
		c.n.emitDelta(t.publicID, delta)
	}
	switch m.Method {
	case "turn/started", "turn/completed", "thread/settings/updated", "thread/reverted",
		"thread/status/changed", "thread/archived", "thread/unarchived", "thread/closed", "thread/name/updated", "thread/queue/changed", "item/plan/delta", "turn/plan/updated":
		c.n.notifyCodex()
	}
}

func remoteInteractionID(machine, instance, generation, thread string, id json.RawMessage) string {
	return codexdaemon.InteractionID(machine, instance, generation, thread, codexRequestKey(id))
}

// dialCodex is the node shell for the hardened WebSocket dial extracted into
// codexdaemon (W9-A5a).
func dialCodex(ctx context.Context, target string, client *http.Client) (socket *websocket.Conn, status int, returned time.Time, err error) {
	return codexdaemon.Dial(ctx, target, client)
}
