package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errCodexNoOwner = errors.New("没有可共享的 app-server 运行入口")

type remotePlan struct {
	item, turn, text string
	phoneTurn        bool
	exitEpoch        uint64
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
	queueEpoch                                                    *byte
	queueClosed                                                   bool
	id, publicID, title, cwd, path, status, turn, parent, partial string
	liveItemID, liveTurnID, liveKind, livePhase                   string
	liveStreaming                                                 bool
	startedTools                                                  map[string]bool
	priorTools                                                    map[string]bool
	completedLiveItems                                            map[string]bool
	// ended is the last turn turn/completed ended: a snapshot read before it (join, activeTurn, the metadata read)
	// does not bring it back, and its completion arriving again is not another end (#5598).
	ended string
	// model and effort are what the app-server says the thread is configured with (codex_effort.go); "" unknown / unset.
	model, effort       string
	permissions         codex.ThreadPermissions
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
	archivedAt          time.Time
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
	checklist codexdaemon.Checklist
}

type remoteAsk struct {
	cancel              context.CancelFunc
	thread, interaction string
	phoneTurn           bool
	exitEpoch           uint64
}

type codexRemote struct {
	queues                codexqueue.WireCache[*codexRemote]
	n                     *Node
	spec                  proto.CodexServer
	generation            string
	wire                  *nodeassistant.CodexConn
	turns                 codexdaemon.TurnDriver // sends to this connection's threads and stops their turns; set with the connection
	socket                *websocket.Conn
	ctx                   context.Context
	cancel                context.CancelFunc
	done                  chan struct{}
	once                  sync.Once
	delivery              sync.Mutex
	mu                    sync.Mutex
	threads               map[string]remoteThread
	asks                  map[string]*remoteAsk
	joins                 keyqueue.Queue
	settings              keyqueue.Queue
	unmanaged             bool
	settingsUnsupported   bool
	sampleUnsupported     bool // app-server returned method_not_found / unsupported for thread/sample (#49310)
	finished              map[string]bool
	ready                 bool
	userAgent, platformOs json.RawMessage
	// models: the efforts each model takes, from model/list (codex_effort.go); nil until read.
	models map[string]agentexec.CodexModelEfforts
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
	// Shared paginated thread/loaded/list cache, release state, and bounded worker pools (#13578).
	loadedCache codexdaemon.LoadedCache
	release     codexdaemon.RemoteReleaseState
	joinPool    codexdaemon.WorkerPool
	releasePool codexdaemon.WorkerPool
	refreshWG   sync.WaitGroup
}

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
	now, print := time.Now(), codexdaemon.EndpointPrint(spec.Endpoint) // a few lstats, outside the lock
	r.mu.Lock()
	old = r.remotes[spec.ID]
	if old != nil && old.spec == spec || old == nil && !r.retryBook.Due(spec.ID, spec, now, print) { // codex_backoff.go
		r.mu.Unlock()
		return
	}
	// The hub's inventory may have replaced this discovery since the attach loop took its snapshot.
	if codexhome.DiscoveredControlServer(spec) && !slices.Contains(r.config.Servers, spec) {
		r.mu.Unlock()
		return
	}
	r.retryBook.Begin(spec.ID, spec, now, print)
	cctx, cancel := context.WithCancel(ctx)
	c := &codexRemote{n: n, spec: spec, generation: newUUID(), ctx: cctx, cancel: cancel, done: make(chan struct{}), threads: map[string]remoteThread{}, asks: map[string]*remoteAsk{}, finished: map[string]bool{}}
	c.turns = codexdaemon.NewTurnDriver(c)
	if old != nil {
		old.queues.Retire()
	}
	r.remotes[spec.ID] = c
	r.mu.Unlock()
	if old != nil {
		old.close()
	}
	go c.run()
}

func (c *codexRemote) run() {
	reached := false // the handshake went through: the endpoint's backoff ends (codex_backoff.go)
	defer func() {
		c.close()
		c.n.codices.mu.Lock()
		if c.n.codices.remotes[c.spec.ID] == c {
			delete(c.n.codices.remotes, c.spec.ID)
			c.n.codices.retryBook.End(c.spec.ID, c.spec, reached)
		}
		c.n.codices.mu.Unlock()
	}()
	target, client, err := codexdaemon.ValidateEndpoint(c.spec.Endpoint)
	if err != nil {
		diag := codexDiagEndpointInvalid
		if codexdaemon.ControlSocketGone(c.spec.Endpoint, c.spec.Home) {
			diag = codexDiagSocketGone
		}
		c.n.codices.setRemoteDiag(c.spec.Endpoint, diag)
		return
	}
	socket, status, returned, err := codexdaemon.Dial(c.ctx, target, client)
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
		if codexdaemon.ControlSocketGone(c.spec.Endpoint, c.spec.Home) {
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
	wire := nodeassistant.NewCodexWire(c.done, func(b []byte) error {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		return socket.Write(ctx, websocket.MessageText, b)
	}, c.message)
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
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) == nil {
				wire.Receive(m)
			}
		}
	}()
	userAgent, platformOs, homeMismatch, err := codexdaemon.Handshake(c.ctx, wire.Call, wire.Send, c.n.Version, c.spec.Home, c.n.home, canonicalCodexHome)
	if err != nil {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	if homeMismatch {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHomeMismatch)
		return
	}
	if err = c.refresh(); err != nil {
		c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	c.mu.Lock()
	c.userAgent, c.platformOs = userAgent, platformOs
	c.ready = true
	c.mu.Unlock()
	c.n.codices.setRemoteDiag(c.spec.Endpoint, codexDiagNone)
	reached = true
	c.n.notifyCodex()
	c.n.releaseCodexThreads(c.ctx)
	go c.loadModels()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if rejoin := codexdaemon.RejoinIDs(c.n.codexInventory().Joined, c.spec.ID, c.n.codices.exits.IsExited); len(rejoin) > 0 {
			c.enqueueBackgroundJoins(rejoin)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-tick.C:
			if c.refresh() != nil {
				return
			}
			c.n.releaseCodexThreads(c.ctx)
		}
	}
}

func (c *codexRemote) close() {
	c.once.Do(func() {
		c.delivery.Lock()
		defer c.delivery.Unlock()
		c.cancel()
		c.mu.Lock()
		c.queues.Retire()
		c.ready = false
		c.release.ClearLoaded()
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
			wire.Lost()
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
	ids, err := codexdaemon.ListLoadedThreads(ctx, c.wire.Call)
	if err != nil {
		return nil, err
	}
	c.loadedCache.Note(ids, time.Now())
	return ids, nil
}

func (c *codexRemote) enqueueBackgroundJoins(ids []string) {
	c.joinPool.Enqueue(c.ctx, ids, func(id string) {
		owner, t, err := c.n.codexOwner(id)
		if err != nil || owner != c || t.joined || c.n.codices.exits.IsExited(id) || !c.n.cx.joins.Start(id, time.Now(), codexJoinRetry) {
			return
		}
		jctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		err = c.joinWithMode(jctx, id, false, false, true)
		cancel()
		c.n.cx.joins.End(id, err, time.Now(), codexJoinRetry, codexJoinRetryMax)
		if err != nil {
			if c.ctx.Err() == nil {
				c.n.logf("codex %s: joining it on app-server %s failed, it stays on the terminal: %v", id, c.spec.ID, err)
			}
			return
		}
		c.n.logf("codex %s: joined on app-server %s", id, c.spec.ID)
	})
}

func (c *codexRemote) reserveSend(raw string) func() {
	if c == nil {
		return func() {}
	}
	return c.release.ReserveWith(&c.mu, raw)
}

func (c *codexRemote) askFlagsLocked(thread string) (hasStale, hasPhone bool) {
	for _, ask := range c.asks {
		if ask.thread == thread {
			if ask.phoneTurn {
				hasPhone = true
			} else {
				hasStale = true
			}
		}
	}
	return hasStale, hasPhone
}

func (c *codexRemote) threadIdleLocked(t remoteThread) bool {
	_, hasPhoneAsk := c.askFlagsLocked(t.id)
	return c.release.ThreadIdle(t.id, t.status, t.turn, t.startingPersonaTurn, t.plan != nil && t.plan.phoneTurn, hasPhoneAsk)
}

func (c *codexRemote) threadIdle(t remoteThread) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadIdleLocked(t)
}

func (c *codexRemote) threadReleasableLocked(t remoteThread) bool {
	hasStale, hasPhoneAsk := c.askFlagsLocked(t.id)
	return c.release.ThreadReleasable(t.id, t.status, t.turn, t.personaTurn, t.startingPersonaTurn,
		hasStale, t.plan != nil && t.plan.phoneTurn, hasPhoneAsk)
}

func (c *codexRemote) threadReleasable(t remoteThread) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadReleasableLocked(t)
}

func (c *codexRemote) drainExitedAsksLocked(raw string, t *remoteThread) (cancelAsks []*remoteAsk, cleared bool) {
	if !c.release.CanDismissStaleAsks(raw, t.personaTurn, t.startingPersonaTurn) {
		return nil, false
	}
	// Never cancel a valid post-exit phone-turn plan or approval card.
	if t.plan != nil && !t.plan.phoneTurn {
		t.plan.stop()
		t.plan = nil
		cleared = true
	}
	for key, ask := range c.asks {
		if ask.thread == raw && !ask.phoneTurn {
			delete(c.asks, key)
			cancelAsks = append(cancelAsks, ask)
			cleared = true
		}
	}
	_, hasPhoneAsk := c.askFlagsLocked(raw)
	if t.status == proto.StatusBlocked && t.turn == "" && len(cancelAsks) > 0 && !hasPhoneAsk {
		t.status = proto.StatusIdle
	}
	if cleared {
		t.revision++
		c.threads[raw] = *t
	}
	return cancelAsks, cleared
}

func (c *codexRemote) notifyDismissedAsks(asks []*remoteAsk) {
	for _, ask := range asks {
		if c.n.peer != nil {
			_ = c.n.peer.Notify("interaction.dismiss", map[string]any{"id": ask.interaction})
		}
		ask.cancel()
	}
}

func (c *codexRemote) dismissExitedStaleInteractions(id string) {
	if c == nil || !c.n.codices.exits.IsExited(id) {
		return
	}
	src, ok := c.n.codexSource(id)
	if !ok {
		return
	}
	c.mu.Lock()
	t, loaded := c.threads[src.thread]
	var cancelAsks []*remoteAsk
	var cleared, hasPhone bool
	if loaded {
		cancelAsks, cleared = c.drainExitedAsksLocked(src.thread, &t)
		_, hasPhoneAsk := c.askFlagsLocked(src.thread)
		hasPhone = hasPhoneAsk || (t.plan != nil && t.plan.phoneTurn) || !c.release.CanDismissStaleAsks(src.thread, t.personaTurn, t.startingPersonaTurn)
	}
	c.mu.Unlock()
	c.notifyDismissedAsks(cancelAsks)
	if loaded && cleared && !hasPhone {
		c.n.cx.forgetChildApprovals(c, id)
		c.n.listPolicy.Suggestions().DropNative(id)
		c.n.notifyCodex()
	}
}

func (c *codexRemote) enqueueBackgroundReleases(ids []string) {
	c.releasePool.Enqueue(c.ctx, ids, func(id string) {
		exits := c.n.codices.exits
		token, ok := exits.StartRelease(id, c.generation, exits.Now())
		if !ok {
			return
		}
		uctx, cancel := context.WithTimeout(c.ctx, exits.UnsubscribeTimeout())
		_, err := c.unsubscribeIdle(uctx, id, token)
		cancel()
		if err != nil && c.ctx.Err() == nil {
			c.n.logf("codex %s: releasing exited thread on app-server %s failed: %v", id, c.spec.ID, err)
		}
	})
}

func (c *codexRemote) unsubscribeIdle(ctx context.Context, id string, token uint64) (bool, error) {
	exits := c.n.codices.exits
	releaseJoin, err := c.joins.Enter(ctx, id)
	if err != nil {
		exits.EndRelease(id, c.generation, token, err, exits.Now())
		return false, err
	}
	defer releaseJoin()
	settled := false
	settle := func(gen string, rerr error) {
		if !settled {
			settled = true
			exits.EndRelease(id, gen, token, rerr, exits.Now())
		}
	}
	defer settle("", nil)
	if !exits.IsExited(id) {
		return false, nil
	}
	src, ok := c.n.codexSource(id)
	if !ok {
		return false, nil
	}
	c.mu.Lock()
	t, loaded := c.threads[src.thread]
	if !c.ready || c.wire == nil || !loaded {
		c.mu.Unlock()
		return false, nil
	}
	cancelAsks, _ := c.drainExitedAsksLocked(src.thread, &t)
	if !c.threadIdleLocked(t) {
		c.mu.Unlock()
		c.notifyDismissedAsks(cancelAsks)
		return false, nil
	}
	wire := c.wire
	c.mu.Unlock()
	c.notifyDismissedAsks(cancelAsks)
	c.n.cx.forgetChildApprovals(c, id)
	c.n.listPolicy.Suggestions().DropNative(id)
	if err := wire.Call(ctx, "thread/unsubscribe", map[string]any{"threadId": src.thread}, nil); err != nil {
		c.mu.Lock()
		if cur, exists := c.threads[src.thread]; exists {
			cur.joined = false
			cur.revision++
			c.threads[src.thread] = cur
		}
		c.mu.Unlock()
		settle(c.generation, err)
		return false, err
	}
	c.mu.Lock()
	if cur, exists := c.threads[src.thread]; exists {
		cur.joined = false
		cur.revision++
		c.threads[src.thread] = cur
		c.queues.Forget(id)
	}
	c.mu.Unlock()
	settle(c.generation, nil)
	c.n.notifyCodex()
	return true, nil
}

type remoteThreadData struct {
	ID             string                         `json:"id"`
	Name           string                         `json:"name"`
	Model          string                         `json:"model"`
	Effort         string                         `json:"reasoningEffort"` // configured now; null (unset) reads as ""
	Preview        string                         `json:"preview"`
	Cwd            string                         `json:"cwd"`
	Path           string                         `json:"path"`
	HistoryMode    string                         `json:"historyMode"`
	ParentThreadID string                         `json:"parentThreadId"`
	Ephemeral      bool                           `json:"ephemeral"`
	Source         json.RawMessage                `json:"source"`
	Turns          []codexdaemon.TurnSummary      `json:"turns"`
	Status         codexdaemon.RemoteThreadStatus `json:"status"`
}

func (d remoteThreadData) CodexThreadID() string { return d.ID }

func (d remoteThreadData) parentThread() string {
	if d.ParentThreadID != "" {
		return d.ParentThreadID
	}
	if parent, _, sub := codexdesktop.ParseCodexSourceObject(d.Source); sub {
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
	beforeEpochs := make(map[string]uint64, len(c.threads))
	for _, t := range c.threads {
		if t.publicID != "" {
			beforeEpochs[t.publicID] = c.n.codices.exits.Epoch(t.publicID)
		}
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, budget)
	defer cancel()
	ids, err := c.loaded(ctx)
	if err != nil {
		return err
	}
	loadedSet := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if validID(raw) {
			loadedSet[raw] = true
		}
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
		if b, ok := c.slow[raw]; ok && now.Sub(b.at) < codex.RetryWait(b.fails)-codex.RetrySlack {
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
	results := codexdaemon.ReadBatchConcurrently(ctx, reads, codexReadWorkers, wait, func(rctx context.Context, raw string) (remoteThreadData, error) {
		var reply struct {
			Thread remoteThreadData `json:"thread"`
		}
		err := c.wire.Call(rctx, "thread/read", map[string]any{"threadId": raw, "includeTurns": false}, &reply)
		return reply.Thread, err
	})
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
		readEnded[raw], readCut[raw] = r.Asked() && !r.Cut(), r.Asked() && r.Cut()
		if r.Cut() || r.Err() != nil {
			// Still loaded, just not read this time (a slow or failed call): keep the last copy and its asks.
			if r.Cut() {
				cut++
			} else {
				if failed == 0 {
					firstErr = r.Err()
				}
				failed++
				timedOut[raw] = errors.Is(r.Err(), context.DeadlineExceeded)
				settled[raw] = !timedOut[raw]
			}
			if t.id != "" {
				next[raw] = t
			}
			continue
		}
		settled[raw] = true
		d := r.Data()
		// Ephemeral threads are Codex's own background jobs (a title, say): no rollout, never resumable, and they stay
		// loaded as "active" after they finish. Not a conversation, so not a session; and since a thread is ephemeral
		// or not from its creation, not read again while it stays loaded (codexSeen).
		if d.ID == raw && d.Ephemeral {
			found[raw] = true
		}
		if d.ID != raw || d.Status.Type() == "notLoaded" || d.Ephemeral {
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
			// Keep the raw thread ID: decorateCodexSessionIn maps ancestry to public IDs once.
			c.n.registerCodex(c.spec.Home, t.parent, "")
		}
		if t.files == nil {
			t.files = map[string][]string{}
		}
		t.status = d.Status.SessionStatus()
		if d.Status.Type() == "active" {
			t.archived = false
			t.interrupted = false
		} else {
			t.turn = ""
			t.resetLiveTurn()
			if t.archived && t.status == proto.StatusDone {
				t.status = proto.StatusIdle
			}
		}
		t.turn, t.interrupted = codexdaemon.ResolveTurns(d.Turns, t.ended, d.Status.Type(), t.turn, false, t.interrupted)
		next[raw] = t
	}
	if failed > 0 || cut > 0 {
		c.n.logf("%s", codexdaemon.FormatReadFailures(c.spec.ID, len(reads), failed, cut, waiting, ephemeral, timedOut, firstErr, ctx.Err()))
	}
	c.mu.Lock()
	if !c.release.SetLoaded(snapSeq, loadedSet) {
		c.mu.Unlock()
		return nil
	}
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
			t.queueEpoch, t.queueClosed = old.queueEpoch, old.queueClosed
			t.personaTurn, t.startingPersonaTurn, t.externalTurn = old.personaTurn, old.startingPersonaTurn, old.externalTurn
			t.permissions = old.permissions
			t.plan = old.plan
			t.checklist = old.checklist
			if old.revision != seenRevision[raw] || old.provisional {
				t.joined, t.archived, t.turn, t.partial, t.liveItemID, t.liveTurnID, t.liveKind, t.livePhase, t.liveStreaming, t.startedTools, t.priorTools, t.completedLiveItems, t.files, t.status, t.revision, t.buffer, t.lastDelta = old.joined, old.archived, old.turn, old.partial, old.liveItemID, old.liveTurnID, old.liveKind, old.livePhase, old.liveStreaming, old.startedTools, old.priorTools, old.completedLiveItems, old.files, old.status, old.revision, old.buffer, old.lastDelta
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
		t.personaTurn, t.externalTurn = codexdaemon.ResolveExternalTurn(t.status, t.turn, t.personaTurn, t.startingPersonaTurn, t.externalTurn)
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
			c.queues.Forget(t.publicID)
			gone = append(gone, t)
		}
	}
	for raw, t := range next {
		if t.queueEpoch == nil {
			t.queueEpoch = new(byte)
			next[raw] = t
		}
	}
	c.threads = next
	c.mu.Unlock()
	for _, t := range gone { // no longer loaded: an effort still waiting for its next turn is not for a later one
		c.n.dropCodexPending(t.publicID, c.generation, t.id)
		if !loadedSet[t.id] {
			c.n.codices.exits.NoteUnloadedFenced(t.publicID, c.spec.ID, beforeEpochs[t.publicID])
		}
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

// codexSharedRemoteIn is the shared app-server of home.
func (n *Node) codexSharedRemoteIn(home string, pass *listFS) *codexRemote {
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
		c.threads[src.thread] = remoteThread{queueEpoch: new(byte),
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
				c.queues.Forget(cur.publicID)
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

	var reply codex.ThreadReply[remoteThreadData]
	if err := wire.Call(ctx, "thread/resume", map[string]any{"threadId": src.thread, "excludeTurns": true}, &reply); err != nil {
		rollback()
		if codexdaemon.WriterBusy(err) != nil {
			return takeoverRefusal("writer_busy")
		}
		return err
	}
	if reply.Thread().ID != src.thread {
		rollback()
		return errors.New("app-server 接入返回了不同的会话")
	}
	d := reply.Thread()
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
	if t.permissions.Revision() == existing.permissions.Revision() {
		reply.Observe(&t.permissions)
	}
	if title := firstNonEmpty(d.Name, d.Preview); title != "" {
		t.title = title
	}
	if threadCwd := stripWinExtendedPath(d.Cwd); threadCwd != "" {
		t.cwd = threadCwd
	} else if t.cwd == "" {
		t.cwd = stripWinExtendedPath(cwd)
	}
	t.path = firstNonEmpty(stripWinExtendedPath(d.Path), t.path, src.path)
	if m := firstNonEmpty(reply.Model(), d.Model); m != "" && (!eventsArrived || t.model == "") {
		t.model, t.effort = m, firstNonEmpty(reply.Effort(), d.Effort)
	}
	if tier := transcript.CodexServiceTier(reply.ServiceTier()); tier != "" && t.serviceTier == "" {
		t.serviceTier = tier
		t.serviceTierRevision++
	}
	if t.files == nil {
		t.files = map[string][]string{}
	}
	if !eventsArrived {
		t.status = d.Status.SessionStatus()
	}
	t.turn, t.interrupted = codexdaemon.ResolveTurns(d.Turns, t.ended, d.Status.Type(), t.turn, true, t.interrupted)
	t.personaTurn, t.externalTurn = codexdaemon.ResolveExternalTurn(t.status, t.turn, t.personaTurn, t.startingPersonaTurn, t.externalTurn)
	t.revision++
	c.threads[src.thread] = t
	c.mu.Unlock()
	c.n.cx.forgetChildApprovals(c, id)
	closeReady()
	c.checkPermissionSupport(ctx, t)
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
	return c.joinWithMode(ctx, id, remember, remember, false)
}

func (c *codexRemote) joinWithMode(ctx context.Context, id string, explicit, remember, autoBackground bool) error {
	// Capture exit fence BEFORE waiting on the per-thread queue so a join that
	// began before grace expiry cannot write back config.Joined afterwards.
	exitedBeforeQueue, fence := c.n.codices.exits.JoinFence(id)
	if autoBackground && exitedBeforeQueue {
		return nil
	}
	if exitedBeforeQueue {
		remember = false
	}
	releaseJoin, err := c.joins.Enter(ctx, id)
	if err != nil {
		return err
	}
	defer releaseJoin()
	exitedAtHead, fenceAtHead := c.n.codices.exits.JoinFence(id)
	if autoBackground && exitedAtHead {
		return nil
	}
	if exitedAtHead || fenceAtHead != fence {
		remember = false
	}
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
	if t.parent != "" && explicit {
		return refusal("codex_read_only", "这个子 Agent 由父 Agent 驱动", nil)
	}
	if t.joined {
		return nil
	}
	loadedSet, err := c.loadedCache.Get(ctx, c.ctx, explicit, codexdaemon.DefaultLoadedCacheTTL, codexRefreshWait, c.loaded)
	if err != nil || !loadedSet[t.id] {
		return refusal("codex_read_only", "会话已不在原 app-server 中运行，未恢复或新建会话", nil)
	}
	// Subscribe to the loaded thread with its existing runtime configuration.
	var reply codex.ThreadReply[remoteThreadData]
	c.mu.Lock()
	joining := c.threads[t.id]
	joining.joined = true
	joining.revision++
	c.threads[t.id] = joining
	c.mu.Unlock()
	if err = c.wire.Call(ctx, "thread/resume", map[string]any{"threadId": t.id, "excludeTurns": true}, &reply); err != nil {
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
	if reply.Thread().ID != t.id {
		return errors.New("app-server 接入返回了不同的会话")
	}
	c.mu.Lock()
	current, ok := c.threads[t.id]
	if ok {
		current.joined = true
		if current.permissions.Revision() == t.permissions.Revision() {
			reply.Observe(&current.permissions)
		}
		if tier := transcript.CodexServiceTier(reply.ServiceTier()); tier != "" && current.serviceTier == "" {
			current.serviceTier = tier
			current.serviceTierRevision++
		}
		current.revision++
		if threadPath := stripWinExtendedPath(reply.Thread().Path); threadPath != "" {
			current.path = threadPath
		}
		if m := firstNonEmpty(reply.Model(), reply.Thread().Model); m != "" {
			current.model, current.effort = m, firstNonEmpty(reply.Effort(), reply.Thread().Effort)
		}
		current.turn, current.interrupted = codexdaemon.ResolveTurns(reply.Thread().Turns, current.ended, reply.Thread().Status.Type(), current.turn, false, current.interrupted)
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	if ok {
		c.n.cx.forgetChildApprovals(c, id)
		c.checkPermissionSupport(ctx, current)
	}
	if remember && ok {
		c.mu.Lock()
		stillJoined := c.ready && c.threads[t.id].joined
		c.mu.Unlock()
		remembered := false
		if stillJoined {
			c.n.codices.mu.Lock()
			if c.n.codices.remotes[c.spec.ID] == c && c.n.codices.exits.CanRememberJoin(id, fence) {
				if c.n.codices.config.Joined == nil {
					c.n.codices.config.Joined = map[string]string{}
				}
				c.n.codices.config.Joined[id] = c.spec.ID
				remembered = true
			}
			c.n.codices.mu.Unlock()
		}
		if remembered {
			c.n.rememberCodex()
		}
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
	exited := n.codices != nil && n.codices.exits.IsExited(id)
	if err := c.joinWithMode(ctx, id, true, !exited, false); err != nil {
		return err
	}
	if exited {
		n.codices.exits.NoteTransientJoin(id)
	}
	return nil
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
	n.listPolicy.Suggestions().DropNative(id)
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
		return codexdaemon.ErrPlanSuperseded
	}
	if !planDecision && errors.Is(err, errCodexNoOwner) {
		if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
			return n.sendCodexDesktopFollowup(ctx, id, src, text, images, opts.steer && !opts.literal)
		}
	}
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	exited := n.codices != nil && n.codices.exits.IsExited(id)
	unreserve := c.reserveSend(t.id)
	turnActive := false
	defer func() {
		unreserve()
		if exited && !turnActive {
			c.enqueueBackgroundReleases([]string{id})
		}
	}()
	if err = c.joinWithMode(ctx, id, true, !exited, false); err != nil {
		if conflict := codexdaemon.WriterBusy(err); conflict != nil {
			return conflict
		}
		return refusal("codex_read_only", err.Error(), nil)
	}
	if exited {
		n.codices.exits.NoteTransientJoin(id)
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
	wireText := n.attachOriginalImageNotes(text, images)
	var skills []codexdaemon.Skill
	for _, skill := range selected {
		skills = append(skills, codexdaemon.Skill{Name: skill.Name, Path: skill.Path})
	}
	previous := c
	release, err := c.settings.Enter(ctx, t.id)
	if err != nil {
		return err
	}
	defer release()
	c, t, err = n.codexOwnerCtx(ctx, id)
	if planDecision && (err != nil || decision.owner != c) {
		return codexdaemon.ErrPlanSuperseded
	}
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	if len(selected) > 0 && c != previous {
		return localext.SelectionError(assistantskills.ErrReference)
	}
	if c != previous || t.permissions.Uncertain() {
		return nodeassistant.CodexSettingsUnknown(ctx)
	}

	clientID := sessionexec.SendTrace(ctx)
	answer, err := c.turns.Send(ctx, codexdaemon.Message{Session: id, Thread: t.id, Now: codexdaemon.NewThreadState(t.status, t.turn, t.startingPersonaTurn),
		ID: wireids.ClientMsgID(cmp.Or(clientID, newUUID())), Skills: skills, Text: wireText, Pictures: paths, WhenBusy: n.codexWhenBusy(ctx, id, c, t, opts)})
	took := answer.Settings
	picked := took.Model != "" || took.Effort != ""
	if answer.Refused && picked {
		// Codex refused a turn that carried the choice: drop it, so it does not fail every message after this one.
		n.dropCodexPending(id, c.generation, t.id)
	}
	if err != nil {
		if answer.Began {
			c.mu.Lock()
			cur := c.threads[t.id]
			cur.startingPersonaTurn = false
			c.threads[t.id] = cur
			c.mu.Unlock()
		}
		if errors.Is(err, codexdaemon.ErrBusy) {
			return a2aBusy()
		}
		return err
	}
	turnActive = true
	if answer.Outcome == agentexec.SendQueued {
		markSendQueued(ctx)
		if clientID != "" {
			n.noteCodexQueued(id, c.spec.Home, t.id, clientID, codexqueue.SourceWire)
		}
		c.mu.Lock()
		if cur, ok := c.threads[t.id]; ok && cur.queueEpoch == t.queueEpoch && !cur.queueClosed && !cur.archived {
			c.queues.Append(id, text, time.Now(), codexQueueCacheTTL)
			c.refreshQueueLocked(cur)
		}
		c.mu.Unlock()
	}
	if took.LeavesReadOnly {
		n.state.LeaveReadonly(id, decision.afterMode, codexModeIsReadOnly)
	}
	if picked {
		n.codexTurnSettingsTaken(id, c, t.id, took.Model, took.Effort)
	}
	if answer.Began {
		c.mu.Lock()
		t = c.threads[t.id]
		t.startingPersonaTurn = false
		t.externalTurn = false
		t.interrupted = false
		if answer.Turn != "" {
			t.personaTurn = answer.Turn
			t.turn = answer.Turn
			t.status = proto.StatusWorking
			t.revision++
		}
		c.threads[t.id] = t
		c.mu.Unlock()
	}
	n.notifyCodex()
	return nil
}

func (n *Node) codexWhenBusy(ctx context.Context, id string, c *codexRemote, t remoteThread, opts codexInputOptions) codexdaemon.WhenBusy {
	_, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	_, a2a := ctx.Value(a2aIdleKey{}).(bool)
	blocked := t.status == proto.StatusBlocked || t.plan != nil || c.hasThreadAsk(t.id) || n.steerBlocked(id)
	return codexdaemon.SelectWhenBusy(planDecision, a2a, opts.literal, blocked, opts.steer, sessionassistant.QueuesExplicitly(ctx))
}

func (c *codexRemote) activeTurn(ctx context.Context, thread string) string {
	turn, _, _ := c.turnState(ctx, thread)
	return turn
}

func (c *codexRemote) turnState(ctx context.Context, thread string) (string, bool, bool) {
	turn, interrupted, hasTurns, ok := codexdaemon.ReadTurnState(ctx, c.wire.Call, thread)
	if !ok {
		return "", false, false
	}
	c.mu.Lock()
	if t, exists := c.threads[thread]; exists {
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

// BeginTurn reads what the turn takes along when it is about to start, not before: a message may first have tried to
// join the turn before it. The last look at a confirmed plan shares the critical section of the mark.
func (c *codexRemote) BeginTurn(ctx context.Context, id, thread string) (codexdaemon.TurnSettings, error) {
	var take, none codexdaemon.TurnSettings
	n := c.n
	decision, planDecision := ctx.Value(codexPlanDecisionKey{}).(codexPlanDecision)
	c.mu.Lock()
	t := c.threads[thread]
	c.mu.Unlock()
	// Model and/or effort the phone chose that its app-server could not take on its own (codex_effort.go): a turn
	// takes them for itself and the turns after; a steer cannot, so they wait for the next turn.
	take.Model, take.Effort = n.pendingCodexSettings(id, c, t, nil).Values()
	if planDecision {
		current, err := c.verifyPlan(ctx, t, decision.plan)
		if err != nil {
			return none, err
		}
		if decision.afterMode != "" {
			model := firstNonEmpty(take.Model, current.Model, t.model)
			effort := firstNonEmpty(take.Effort, current.Effort, t.effort)
			if model == "" {
				path := firstNonEmpty(stripWinExtendedPath(current.Path), t.path)
				if st, err := os.Stat(path); err == nil {
					meta := n.metaNow(path, st)
					model, effort = meta.model, firstNonEmpty(effort, meta.effort)
				}
				if model == "" {
					return none, errors.New("Codex did not report the plan's model")
				}
			}
			st, _ := n.state.Get(id)
			take.LeavesReadOnly = codexModeIsReadOnly(st.AppMode())
			collaboration, policy := codex.ContinuePlan(model, effort, c.efforts(model), decision.afterMode, take.LeavesReadOnly)
			take.Collaboration, take.Policy = &collaboration, policy
		}
	}
	if (!planDecision || decision.afterMode == "") && n.state != nil {
		if st, ok := n.state.Get(id); ok && codexModeIsReadOnly(st.AppMode()) {
			take.Policy = codex.PolicyFor(st.AppMode()).Turn("")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.threads[thread]
	if planDecision {
		if !c.planCurrent(cur, decision.plan) || ctx.Err() != nil {
			return none, codexdaemon.ErrPlanSuperseded
		}
		cur.plan = nil // this decision's own turn should not cancel its in-flight reply
	}
	cur.startingPersonaTurn = true
	c.threads[thread] = cur
	return take, nil
}

// SeenTurn, ReadTurn, Call and BeginTurn above are what the connection's own turn driver works with (codexdaemon.TurnConn).
func (c *codexRemote) SeenTurn(thread string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threads[thread].turn
}

func (c *codexRemote) ReadTurn(ctx context.Context, thread string) string {
	return c.activeTurn(ctx, thread)
}

func (c *codexRemote) Call(ctx context.Context, method string, params, reply any) error {
	return c.wire.Call(ctx, method, params, reply)
}

func (n *Node) interruptCodex(ctx context.Context, id string) error {
	_, err := codexTurn{n}.Interrupt(ctx, agentexec.SessionBinding(id), agentexec.InterruptRequest{})
	return err
}

// interruptCodexActiveTurn stops a running app-server turn for callers like quitAgent that already hold n.typing.lock;
// returns true when turn/interrupt was taken (#12389).
func (n *Node) interruptCodexActiveTurn(ctx context.Context, id string) bool {
	c, t, err := n.codexOwnerCtx(ctx, id)
	return err == nil && t.id != "" && t.parent == "" && c.turns.StopSoon(ctx, t.id)
}

func (c *codexRemote) message(m agentexec.CodexMessage) {
	if len(m.ID) > 0 {
		c.request(m, false)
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
	var ev codexdaemon.RemoteNotification
	if json.Unmarshal(m.Params, &ev) != nil {
		return
	}
	item := ev.Item()
	if m.Method == "serverRequest/resolved" {
		key := codex.RequestKey(ev.RequestID())
		c.mu.Lock()
		c.finished[key] = true
		a := c.asks[key]
		if a != nil && a.thread == ev.ThreadID() {
			delete(c.asks, key)
		}
		c.mu.Unlock()
		c.n.codices.kept.Settled(ev.ThreadID(), key)
		c.n.cx.settleChildApproval(c, codexApprovalRequest{thread: ev.ThreadID(), id: key})
		if a != nil && a.thread == ev.ThreadID() {
			if c.n.peer != nil {
				_ = c.n.peer.Notify("interaction.dismiss", map[string]any{"id": a.interaction})
			}
			a.cancel()
		}
		return
	}
	c.mu.Lock()
	t, ok := c.threads[ev.ThreadID()]
	if !ok {
		c.mu.Unlock()
		return
	}
	delta := ""
	deltaItemID := ""
	emit := false
	refresh := false

	dropSuggest := false
	sampleTurnID := ""
	sampleOK := false
	if m.Method == "turn/started" || m.Method == "thread/closed" || m.Method == "thread/archived" || m.Method == "thread/reverted" || item.Type == "userMessage" && !strings.HasPrefix(item.ClientID, prompts.RefusalID) {
		t.plan.stop()
		t.plan = nil
		dropSuggest = true
	}
	switch m.Method {
	case "thread/status/changed":
		t.status = ev.Status().SessionStatus()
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
		t.permissions.Invalidate()
		t.ended = firstNonEmpty(t.turn, t.ended)
		t.status, t.turn = proto.StatusIdle, ""
		t.resetLiveTurn()
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		t.archived, t.archivedAt = true, time.Now()
		emit, refresh = true, true
	case "thread/unarchived":
		t.archived = false
		refresh = true
	case "thread/closed":
		t.permissions.Invalidate()
		t.ended = firstNonEmpty(t.turn, t.ended)
		t.status, t.turn = proto.StatusDone, ""
		t.resetLiveTurn()
		if t.archived {
			t.status = proto.StatusIdle
		}
		t.externalTurn, t.personaTurn, t.startingPersonaTurn, t.interrupted = false, "", false, false
		emit, refresh = true, true
	case "thread/name/updated":
		if ev.ThreadName() != nil && *ev.ThreadName() != "" {
			t.title = *ev.ThreadName()
		}
		refresh = true
	case "thread/queue/changed":
		refresh = true
		c.refreshQueueLocked(t)
	case "turn/plan/updated":
		if !codexdaemon.ChecklistTurn(ev.TurnID(), t.turn, t.ended) || !t.checklist.Update(json.RawMessage(m.Params)) {
			c.mu.Unlock()
			return
		}
		refresh = true
	case "thread/reverted":
		invalidateCodexPaginated(c.spec.Home)
		t.checklist = codexdaemon.Checklist{}
		t.failure, t.failureKind, t.interrupted = "", "", false
		t.resetLiveTurn()
		emit, refresh = true, true
	case "turn/started":
		t.archived = false
		t.interrupted = false
		t.turn = ev.TurnObjID()
		t.status = proto.StatusWorking
		if t.startingPersonaTurn || (ev.TurnObjID() != "" && ev.TurnObjID() == t.personaTurn) {
			t.externalTurn = false
			if ev.TurnObjID() != "" {
				t.personaTurn = ev.TurnObjID()
			}
		} else {
			t.externalTurn = true
		}
		t.failure, t.failureKind = "", ""
		t.resetLiveTurn()
		emit = true
	case "turn/completed":
		// A turn that began before Persona joined (a resume started with its message, #5598) never had its
		// turn/started here: with no turn known, this is its end, or its live text would stay on the hub.
		if codexdaemon.ShouldCompleteTurn(t.turn, t.ended, ev.TurnObjID()) {
			if p := t.plan; p != nil && p.turn == ev.TurnObjID() && p.cancel == nil {
				if ev.TurnStatus() == "completed" {
					ctx, cancel := context.WithCancel(c.ctx)
					p.cancel = cancel
					go c.confirmPlan(ctx, t, p)
				} else {
					t.plan = nil
				}
			}
			t.turn = ""
			t.ended = ev.TurnObjID()
			t.status = proto.StatusDone
			t.externalTurn = false
			t.personaTurn = ""
			t.startingPersonaTurn = false
			outcome := codexdaemon.ResolveTurnCompletion(ev.TurnStatus(), ev.TurnError())
			t.failure, t.failureKind, t.interrupted = outcome.Failure(), outcome.FailureKind(), outcome.Interrupted()
			t.resetLiveTurn()
			emit = true
			refresh = true
			if ev.TurnStatus() == "completed" && t.failure == "" && !t.interrupted {
				sampleTurnID = ev.TurnObjID()
				sampleOK = true
			}
		}
	case "item/started":
		if item.Type == "fileChange" {
			var paths []string
			for _, ch := range item.Changes {
				paths = append(paths, ch.Path)
			}
			t.files[item.ID] = paths
		}
		if codexdaemon.EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			if item.Type == "agentMessage" || item.Type == "plan" {
				if item.Type == "agentMessage" && item.ID != "" && t.completedLiveItems[item.ID] {
					break
				}
				if t.liveItemID != "" && t.liveItemID != item.ID {
					t.markLiveItemCompleted(t.liveItemID)
				}
				t.partial = ""
				t.buffer = nil
				t.liveStreaming = true
				t.liveKind = item.Type
				t.livePhase = item.Phase
				t.liveTurnID = firstNonEmpty(ev.TurnID(), t.turn)
				t.priorTools = nil
				t.lastDelta = time.Time{}
				if item.Type == "agentMessage" {
					t.liveItemID = item.ID
				} else {
					t.liveItemID = ""
				}
				emit = true
				refresh = true
			} else if codexdaemon.ItemClearsLiveText(item.Type) {
				if item.ID != "" {
					if t.startedTools == nil {
						t.startedTools = map[string]bool{}
					}
					t.startedTools[item.ID] = true
				}
				if !t.liveStreaming && t.partial != "" && t.livePhase != "final_answer" &&
					(t.liveTurnID == "" || ev.TurnID() == "" || ev.TurnID() == t.liveTurnID) {
					// A subsequent turn item after a completed commentary means that message is no longer live;
					// clear the remembered delta without disturbing actively streaming or final_answer messages.
					t.clearLivePreview()
					emit = true
				}
			}
		}
	case "item/agentMessage/delta", "item/plan/delta":
		if !codexdaemon.EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			break
		}
		kind := "agentMessage"
		itemID := ev.ItemID()
		if m.Method == "item/plan/delta" {
			kind = "plan"
			itemID = ""
		}
		if kind == "agentMessage" && itemID != "" && t.completedLiveItems[itemID] {
			break
		}
		startedFresh := false
		if t.liveStreaming {
			if t.liveKind != "" && t.liveKind != kind {
				break
			}
			if kind == "agentMessage" && t.liveItemID != "" && itemID != "" && itemID != t.liveItemID {
				break
			}
			if kind == "agentMessage" && t.liveItemID == "" && itemID != "" {
				t.liveItemID = itemID
			}
		} else {
			if kind == "agentMessage" && t.partial != "" && t.liveItemID != "" && itemID != "" && itemID == t.liveItemID {
				break
			}
			startedFresh = t.partial != ""
			t.buffer = nil
			t.liveStreaming = true
			t.liveKind = kind
			t.livePhase = ""
			t.liveTurnID = firstNonEmpty(ev.TurnID(), t.turn)
			t.liveItemID = itemID
			t.priorTools = nil
		}
		if t.buffer == nil {
			t.buffer = &strings.Builder{}
		}
		t.buffer.WriteString(ev.Delta())
		t.partial = t.buffer.String()
		delta = t.partial
		if kind == "agentMessage" {
			deltaItemID = t.liveItemID
		}
		emit = startedFresh || time.Since(t.lastDelta) >= 80*time.Millisecond
		if emit {
			t.lastDelta = time.Now()
		}
	case "thread/settings/updated": // the thread's settings changed: on the computer, or from here (codex_effort.go)
		t.model, t.effort = t.permissions.ApplyRemote(ev.Settings(), t.model)
		if tier := transcript.CodexServiceTier(ev.Settings().ServiceTier()); tier != "" {
			t.serviceTier = tier
			t.serviceTierRevision++
		}
	case "item/completed":
		if t.joined && !t.provisional && t.parent == "" && item.Type == "plan" && item.ID != "" && strings.TrimSpace(item.Text) != "" {
			key := "plan:" + t.id + ":" + item.ID
			if !c.finished[key] {
				c.finished[key] = true
				t.plan.stop()
				phonePlan := !t.externalTurn && (t.personaTurn != "" || t.startingPersonaTurn || c.release.Reserved(t.id))
				t.plan = &remotePlan{
					item:      item.ID,
					turn:      firstNonEmpty(ev.TurnID(), t.turn),
					text:      item.Text,
					phoneTurn: phonePlan,
					exitEpoch: c.n.codices.exits.Epoch(t.publicID),
				}
			}
		}
		delete(t.files, item.ID)
		refresh = true
		if codexdaemon.EventTurnMatches(ev.TurnID(), t.turn, t.ended) {
			if item.Type == "agentMessage" || item.Type == "plan" {
				if item.Type == "agentMessage" && item.ID != "" && t.completedLiveItems[item.ID] {
					break
				}
				if t.liveStreaming {
					if t.liveKind != "" && t.liveKind != item.Type {
						break
					}
					if item.Type == "agentMessage" && t.liveItemID != "" && item.ID != "" && item.ID != t.liveItemID {
						break
					}
				}
				resolvedID := ""
				if item.Type == "agentMessage" {
					resolvedID = firstNonEmpty(item.ID, t.liveItemID)
					t.markLiveItemCompleted(resolvedID)
				}
				t.partial = item.Text
				t.buffer = nil
				t.liveStreaming = false
				t.liveKind = item.Type
				t.livePhase = firstNonEmpty(item.Phase, t.livePhase)
				t.liveTurnID = firstNonEmpty(ev.TurnID(), t.turn)
				t.priorTools = maps.Clone(t.startedTools)
				if item.Type == "agentMessage" && item.Text != "" {
					t.liveItemID = resolvedID
					deltaItemID = t.liveItemID
				} else {
					t.liveItemID = ""
					t.livePhase = ""
					t.priorTools = nil
				}
				delta = t.partial
				emit = true
			} else if codexdaemon.ItemClearsLiveText(item.Type) {
				wasPrior := item.ID != "" && t.priorTools[item.ID]
				if item.ID != "" {
					delete(t.startedTools, item.ID)
					delete(t.priorTools, item.ID)
				}
				if !t.liveStreaming && t.partial != "" && t.livePhase != "final_answer" && !wasPrior &&
					(t.liveTurnID == "" || ev.TurnID() == "" || ev.TurnID() == t.liveTurnID) {
					t.clearLivePreview()
					emit = true
				}
			}
		}
	}
	switch m.Method {
	case "thread/closed", "thread/archived":
		t.queueClosed = true
		t.queueEpoch = new(byte)
		c.queues.Forget(t.publicID)
	case "thread/started", "thread/unarchived", "turn/started":
		t.queueClosed = false
	}
	t.revision++
	c.threads[ev.ThreadID()] = t
	c.mu.Unlock()
	if dropSuggest {
		c.n.listPolicy.Suggestions().DropNative(t.publicID)
	}
	if sampleOK {
		c.maybeSampleThread(t, sampleTurnID, true)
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
		c.n.emitDeltaItem(t.publicID, delta, deltaItemID)
	}
	if codexdaemon.ShouldNotifyMethod(m.Method) {
		c.n.notifyCodex()
	}
	if (m.Method == "turn/completed" || m.Method == "thread/status/changed") && c.n.codexExitedIdle(t.publicID, t) && c.threadIdle(t) {
		c.enqueueBackgroundReleases([]string{t.publicID})
	}
}

func (t *remoteThread) clearLivePreview() {
	t.partial, t.liveItemID, t.liveTurnID, t.liveKind, t.livePhase, t.liveStreaming = "", "", "", "", "", false
	t.buffer = nil
	t.priorTools = nil
}

func (t *remoteThread) resetLiveTurn() {
	t.clearLivePreview()
	t.startedTools = nil
	t.completedLiveItems = nil
}

func (t *remoteThread) markLiveItemCompleted(id string) {
	if id == "" {
		return
	}
	if t.completedLiveItems == nil {
		t.completedLiveItems = map[string]bool{}
	}
	t.completedLiveItems[id] = true
}

func (c *codexRemote) maybeSampleThread(t remoteThread, turnID string, turnOK bool) {
	if !turnOK || t.id == "" || t.publicID == "" || turnID == "" || t.parent != "" || t.archived || t.provisional || !t.joined || t.plan != nil || c.n.codices.exits.IsExited(t.publicID) {
		return
	}
	c.mu.Lock()
	wire, unsupported, hasAsk := c.wire, c.sampleUnsupported, false
	for _, a := range c.asks {
		if a.thread == t.id {
			hasAsk = true
			break
		}
	}
	c.mu.Unlock()
	if wire == nil || unsupported || hasAsk {
		return
	}
	c.n.listPolicy.Suggestions().StartCodexSample(t.publicID, wire, t.id, turnID,
		func() { c.mu.Lock(); c.sampleUnsupported = true; c.mu.Unlock() },
		func() bool {
			c.mu.Lock()
			cur, ok := c.threads[t.id]
			c.mu.Unlock()
			return ok && cur.turn == "" && cur.ended == turnID && cur.status != proto.StatusWorking && cur.status != proto.StatusBlocked && cur.failure == "" && !cur.interrupted && cur.plan == nil
		}, c.n)
}
