package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The manager outbox keeps pushes and live app updates while the hub is away (docs/operations/hub-restart.md).
// On reconnect the manager reports its snapshot, lists and cards afresh, then hands over queued items in order.

// OutboxStore keeps the outbox (db.DB); nil: nothing is kept while the hub is away (tests, a manager without one).
type OutboxStore interface {
	OutboxAdd(ctx context.Context, it db.OutboxItem, keep int, staleBefore time.Time) error
	OutboxItemsAfter(ctx context.Context, after int64, limit int) ([]db.OutboxItem, error)
	OutboxCount(ctx context.Context) (int, error)
	OutboxDone(ctx context.Context, ids []string) error
}

const (
	outboxPush      = "push"
	outboxBroadcast = "broadcast"
)

var (
	// pushesKept and broadcastsKept bound the outbox, each kind on its own: a hub away for long gets the newest.
	pushesKept     = 1000
	broadcastsKept = 200
	// outboxBatch and outboxBatchBytes bound one manager.outbox.
	outboxBatch      = 100
	outboxBatchBytes = 4 << 20
	// pushKeep: a push older than this is no news any more and is not handed over.
	pushKeep = 24 * time.Hour
	// broadcastKeep: an apps' live update older than this is not handed over. The apps of a hub back after longer
	// start a new stream and load everything again (docs/operations/hub-restart.md "Event resume": the hand-over is taken for 10
	// minutes), and an old update arriving after that would only take them back.
	broadcastKeep = 10 * time.Minute
	outboxRetry   = 5 * time.Second
	outboxWrite   = 5 * time.Second
)

// outbox is BusHub's part of it.
type outbox struct {
	store OutboxStore
	// waiting: items kept and not handed over yet (as far as this process knows); while there are, new ones are kept
	// too, behind them, so the hub gets everything in the order it was made.
	waiting atomic.Int64
	kick    chan struct{}
	// legacy is the connection whose hub answered manager.outbox unknown_method (a hub from before it): on it,
	// items go one by one.
	legacy atomic.Pointer[rpc.Peer]
	mu     sync.Mutex // one hand-over at a time
}

func newOutbox(s OutboxStore) *outbox {
	if s == nil {
		return nil
	}
	return &outbox{store: s, kick: make(chan struct{}, 1)}
}

// report is one connection's "the manager reported its state" (onHello's parts): the outbox waits for it.
type report struct {
	sync.WaitGroup
	done chan struct{}
}

// newReport starts the current connection's report; seal ends adding to it.
func (b *BusHub) newReport() *report {
	r := &report{done: make(chan struct{})}
	b.mu.Lock()
	b.reported = r
	b.mu.Unlock()
	return r
}

func (r *report) seal() {
	go func() {
		r.Wait()
		close(r.done)
	}()
}

// reportedNow is closed once the current connection's report is done (at once before any hello: nothing to wait for).
func (b *BusHub) reportedNow() <-chan struct{} {
	b.mu.Lock()
	r := b.reported
	b.mu.Unlock()
	if r == nil {
		c := make(chan struct{})
		close(c)
		return c
	}
	return r.done
}

// answered recognizes a final hub refusal. Connection failures and timeouts leave delivery uncertain. The
// classification lives in the neutral pushrefuse leaf so the recording module calls it directly.
func answered(err error) bool { return pushrefuse.Answered(err) }

// keep puts it in the outbox; false when it could not (the caller then reports the error it had). A body that is
// not JSON is not kept: it could never be handed over, and would hold everything behind it.
func (b *BusHub) keep(ctx context.Context, id, kind string, body []byte) bool {
	o := b.out
	if !json.Valid(body) {
		b.opts.Logf("outbox: %s: not JSON, not kept", id)
		return false
	}
	keep := pushesKept
	if kind == outboxBroadcast {
		keep = broadcastsKept
	}
	now := time.Now()
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxWrite)
	defer cancel()
	if err := o.store.OutboxAdd(wctx, db.OutboxItem{ID: id, Kind: kind, Body: body, CreatedAt: now}, keep, now.Add(-broadcastKeep)); err != nil {
		b.opts.Logf("outbox: keep %s: %v", id, err)
		return false
	}
	o.waiting.Add(1)
	b.wakeOutbox()
	return true
}

func (b *BusHub) wakeOutbox() {
	o := b.out
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

// refreshOutboxCount includes pushes committed with their source settings.
// Ordinary concurrent enqueues increment waiting separately.
func (b *BusHub) refreshOutboxCount(ctx context.Context) {
	o := b.out
	seen := o.waiting.Load()
	if n, err := o.store.OutboxCount(ctx); err == nil {
		o.waiting.CompareAndSwap(seen, int64(n))
	}
}

// queued: new items go behind kept ones (or the hub is away).
func (b *BusHub) queued() bool { return b.out.waiting.Load() > 0 || !b.Connected() }

// sendPush queues notify.request behind older items, while disconnected, or after an unconfirmed delivery.
func (b *BusHub) sendPush(ctx context.Context, p NotifyRequest) (NotifyResult, error) {
	if b.drQuarantined() {
		return NotifyResult{}, &rpc.Error{Code: assistantwire.CodeDRQuarantined, Message: "manager is in disaster-recovery quarantine safe mode"}
	}
	release, gerr := b.opts.SideEffectGate.Acquire(ctx, "outbox.push")
	if gerr != nil {
		return NotifyResult{}, gerr
	}
	defer release()
	o, id := b.out, p.Notification.ID
	var raw []byte
	if o != nil && id != "" {
		raw, _ = json.Marshal(p.Notification)
	}
	if raw != nil && b.queued() && b.keep(ctx, id, outboxPush, raw) {
		return NotifyResult{OK: true, Queued: true}, nil
	}
	var res NotifyResult
	err := bus.ErrOffline
	if peer := b.client.Peer(); peer != nil {
		var send bool // p is this call's copy: a refused notice is dropped with it
		if p.Notification, send = p.Notification.ForQuestionPreviewHub(b.helloNow(), time.Now(), b.service().pendingIx, i18n.PrivateCardReminder); !send {
			return NotifyResult{}, errNotPending
		}
		res, err = buswire.Call(ctx, peer, assistantwire.NotifyMethod, p)
	}
	err = busError(err)
	if err != nil && !answered(err) && raw != nil && b.keep(ctx, id, outboxPush, raw) {
		return NotifyResult{OK: true, Queued: true}, nil
	}
	return res, err
}

// sendBroadcast is ws.broadcast, kept in the outbox while the hub is away (or while older ones wait there), and when
// it could not be written.
func (b *BusHub) sendBroadcast(ctx context.Context, m Broadcast) error {
	if b.drQuarantined() {
		return &rpc.Error{Code: assistantwire.CodeDRQuarantined, Message: "manager is in disaster-recovery quarantine safe mode"}
	}
	release, gerr := b.opts.SideEffectGate.Acquire(ctx, "outbox.broadcast")
	if gerr != nil {
		return gerr
	}
	defer release()
	if discard, err := b.deletedBroadcast(ctx, m.Message); err != nil {
		return err
	} else if discard {
		return nil
	}
	o := b.out
	if o != nil && b.queued() && b.keep(ctx, "bc_"+randomHex(8), outboxBroadcast, m.Message) {
		return nil
	}
	err := b.client.NotifyContext(context.WithoutCancel(ctx), assistantwire.EventBroadcast, m)
	if err != nil && o != nil && b.keep(ctx, "bc_"+randomHex(8), outboxBroadcast, m.Message) {
		return nil
	}
	return err
}

// runOutbox hands the outbox over whenever the hub is connected, the manager reported its state there and something
// waits, until ctx ends.
func (b *BusHub) runOutbox(ctx context.Context) {
	o := b.out
	if o == nil {
		return
	}
	b.refreshOutboxCount(ctx) // include items left by an earlier manager
	for {
		if b.client.Wait(ctx) != nil {
			return
		}
		down := b.down()
		select {
		case <-ctx.Done():
			return
		case <-down:
			continue
		case <-b.reportedNow():
		}
		if err := b.handOver(ctx); err != nil && ctx.Err() == nil {
			b.opts.Logf("outbox: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(outboxRetry):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-o.kick:
		case <-down:
		}
	}
}

// down is closed when the connection that is up now drops (or at once while there is none).
func (b *BusHub) down() <-chan struct{} {
	if p := b.client.Peer(); p != nil {
		return p.Done()
	}
	c := make(chan struct{})
	close(c)
	return c
}

// handOver sends oldest first and keeps the delivery on the connection whose handshake it reads.
func (b *BusHub) handOver(ctx context.Context) error {
	if b.drQuarantined() {
		return nil
	}
	o, peer := b.out, b.client.Peer()
	if peer == nil {
		return bus.ErrOffline
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var after int64
	var syncErr error
	for {
		if b.drQuarantined() {
			return nil
		}
		seen := o.waiting.Load() // before the read: one kept after it counts, and is not lost by the reset below
		items, err := o.store.OutboxItemsAfter(ctx, after, outboxBatch)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			if syncErr != nil {
				return syncErr
			}
			o.waiting.CompareAndSwap(seen, 0)
			return nil
		}
		now := time.Now()
		var send []assistantwire.OutboxItem
		var stale []string
		send, stale, after, syncErr, err = reconcile.SelectOutboxBatch(
			items, now, pushKeep, broadcastKeep, outboxBatchBytes, outboxPush, outboxBroadcast, syncErr,
			func() (map[string]bool, error) { return b.activeSourceSyncNotices(ctx, now) },
			func(n Notification) (Notification, bool) {
				return n.ForQuestionPreviewHub(b.helloNow(), now, b.service().pendingIx, i18n.PrivateCardReminder)
			},
			func(body []byte) (bool, error) { return b.deletedBroadcast(ctx, body) },
		)
		if err != nil {
			return err
		}
		done, err := b.deliverOutbox(ctx, peer, send)
		if err := o.store.OutboxDone(ctx, append(stale, done...)); err != nil {
			return err
		}
		for current := o.waiting.Load(); !o.waiting.CompareAndSwap(current, max(0, current-int64(len(stale)+len(done)))); current = o.waiting.Load() {
		}
		if err != nil {
			return err
		}
		if len(done) < len(send) {
			return errors.New("the hub took part of the outbox")
		}
	}
}

func (b *BusHub) deletedBroadcast(ctx context.Context, raw []byte) (bool, error) {
	s := b.service()
	if s == nil {
		return false, nil
	}
	return reconcile.CheckDeletedBroadcast(raw, conversationContentEvent, func(conv string) error {
		return s.conversationIDAvailable(ctx, conv)
	})
}

// deliverOutbox hands items to the hub: in one manager.outbox, or one by one to a hub from before it. It returns the
// ids the hub took.
func (b *BusHub) deliverOutbox(ctx context.Context, peer *rpc.Peer, items []assistantwire.OutboxItem) ([]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	release, gerr := b.opts.SideEffectGate.Acquire(ctx, "outbox.deliver")
	if gerr != nil {
		return nil, gerr
	}
	defer release()
	o := b.out
	if o.legacy.Load() != peer {
		res, err := buswire.Call(ctx, peer, assistantwire.OutboxMethod, assistantwire.Outbox{Items: items})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != bus.CodeUnknownMethod {
			return res.Done, err
		}
		o.legacy.Store(peer) // a hub from before manager.outbox: one by one on this connection
	}
	var done []string
	for _, it := range items {
		var err error
		if it.Notification != nil {
			_, err = buswire.Call(ctx, peer, assistantwire.NotifyMethod, NotifyRequest{Notification: *it.Notification})
			err = busError(err)
		} else {
			err = peer.Notify(assistantwire.EventBroadcast, Broadcast{Message: it.Message})
		}
		if err != nil && !answered(err) {
			return done, err
		}
		if err != nil {
			b.opts.Logf("outbox: %s: %v (dropped)", it.ID, err)
		}
		done = append(done, it.ID)
	}
	return done, nil
}

// activeSourceSyncNotices validates the receipt against the active incident. A
// read error keeps the batch for retry. Missing or recovered incidents cancel it.
func (b *BusHub) activeSourceSyncNotices(ctx context.Context, now time.Time) (map[string]bool, error) {
	valid := make(map[string]bool)
	s := b.service()
	if s == nil {
		return nil, errors.New("assistant not yet ready to recheck source sync")
	}
	reader, ok := s.ext.(sourceSyncReader)
	if !ok {
		return valid, nil
	}
	ctx, cancel := context.WithTimeout(ctx, outboxWrite)
	defer cancel()
	incidents, err := reader.SourceSyncIncidents(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range connectorwire.SyncNotices(incidents, now, false) {
		valid[n.ID()] = true
	}
	return valid, nil
}
