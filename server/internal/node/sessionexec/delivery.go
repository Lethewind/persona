package sessionexec

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	DeliveredNone    = "none"
	DeliveredUnknown = "unknown"
)

type sendTraceKey struct{}

// WithSendTrace carries the client message id of a send to whatever delivers it, which hands the id on as its own.
func WithSendTrace(ctx context.Context, clientID string) context.Context {
	return context.WithValue(ctx, sendTraceKey{}, clientID)
}

// SendTrace is the client message id of the send under way, "" when it has none.
func SendTrace(ctx context.Context) string {
	id, _ := ctx.Value(sendTraceKey{}).(string)
	return id
}

// Replace records a late failure of an accepted, queued input. Readers of
// the original receipt keep an immutable result.
func (l *Deliveries) Replace(id string, err error) {
	r := &Receipt{at: time.Now(), done: make(chan struct{}), ttl: sentTTL, err: err}
	close(r.done)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string]*Receipt{}
	}
	l.sent[id] = r
}

// QueueReceipt describes a successful send. Its zero value did not enter a queue. replay: it is an earlier send's,
// answering a repeat that sent nothing (Deliveries.OnceQueued).
type QueueReceipt struct {
	queued, durable, replay bool
}

type queueReceiptKey struct{}

// WithQueueReceipt captures the receiving queue's guarantee for one send.
func WithQueueReceipt(ctx context.Context) (context.Context, *QueueReceipt) {
	q := new(QueueReceipt)
	return context.WithValue(ctx, queueReceiptKey{}, q), q
}

// WithQueuedFlag exposes only the waiting flag to session.send callers.
func WithQueuedFlag(ctx context.Context) (context.Context, *bool) {
	ctx, q := WithQueueReceipt(ctx)
	return ctx, &q.queued
}

// MarkQueued records a hold. Only a queue with a persisted, replayable input can opt in to durability.
func MarkQueued(ctx context.Context, durable bool) {
	if q, ok := ctx.Value(queueReceiptKey{}).(*QueueReceipt); ok {
		*q = QueueReceipt{queued: true, durable: durable}
	}
}

func (q QueueReceipt) Queued() bool  { return q.queued }
func (q QueueReceipt) Durable() bool { return q.queued && q.durable }

// Replayed reports whether q answers a repeat with the receipt of the send that went before it: nothing new was sent.
func (q QueueReceipt) Replayed() bool { return q.replay }

// Deliveries remembers recent sends so a retry is not typed twice.
type Deliveries struct {
	mu   sync.Mutex
	sent map[string]*Receipt
}

type Receipt struct {
	at    time.Time
	done  chan struct{}
	queue QueueReceipt
	ttl   time.Duration
	err   error
}

// Span multiple ten-minute relay confirmation windows without extending ordinary client receipts.
const relayTTL = 30 * time.Minute
const sentTTL = 10 * time.Minute

// Once runs send for a client_msg_id at most once: a retry waits for a send in flight and returns its outcome, or
// succeeds at once after a delivered one. Refused sends (nothing typed) are forgotten, so their retry runs again.
func (l *Deliveries) Once(id string, send func() error) error {
	return l.OnceReplacing(id, nil, send)
}

// Completed returns the cached attempt and whether it can be replaced after an echo check. An in-flight or
// acknowledged send may still be written to the transcript later.
func (l *Deliveries) Completed(id string) (*Receipt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.sent[id]
	if r == nil {
		return nil, true
	}
	select {
	case <-r.done:
		return r, MaybeDelivered(r.err)
	default:
		return r, false
	}
}

// OnceReplacing allows an echo-checked retry to supersede only the specific ambiguous attempt it checked.
func (l *Deliveries) OnceReplacing(id string, previous *Receipt, send func() error) error {
	_, err := l.once(id, previous, sentTTL, func() (QueueReceipt, error) { return QueueReceipt{}, send() })
	return err
}

// SendOnce preserves the original session.send receipt for concurrent and
// later retries, including retries replacing an echo-checked attempt.
func (l *Deliveries) SendOnce(ctx context.Context, id string, previous *Receipt, send func(context.Context) error) (QueueReceipt, error) {
	return l.once(id, previous, sentTTL, func() (QueueReceipt, error) {
		ctx, receipt := WithQueueReceipt(ctx)
		err := send(ctx)
		return *receipt, err
	})
}

// OnceQueued returns the original receipt even when another caller performed the send, Replayed when this call
// sent nothing.
func (l *Deliveries) OnceQueued(id string, send func() (QueueReceipt, error)) (QueueReceipt, error) {
	return l.once(id, nil, relayTTL, send)
}

// OnceQueuedFlag runs send at most once for id and answers a repeat with the first attempt's queued
// flag, so a retry after a lost response keeps reporting the queue instead of a zero answer.
func (l *Deliveries) OnceQueuedFlag(id string, send func() (bool, error)) (bool, error) {
	q, err := l.once(id, nil, sentTTL, func() (QueueReceipt, error) {
		queued, err := send()
		return QueueReceipt{queued: queued}, err
	})
	return q.queued, err
}

func (l *Deliveries) once(id string, previous *Receipt, ttl time.Duration, send func() (QueueReceipt, error)) (QueueReceipt, error) {
	if id == "" {
		return send()
	}
	l.mu.Lock()
	if l.sent == nil {
		l.sent = map[string]*Receipt{}
	}
	for k, r := range l.sent {
		if time.Since(r.at) > r.ttl && (k != id || previous == nil) {
			select {
			case <-r.done:
				delete(l.sent, k)
			default:
			}
		}
	}
	if r := l.sent[id]; r != nil && r != previous {
		l.mu.Unlock()
		<-r.done
		q := r.queue
		q.replay = true
		return q, r.err
	}
	r := &Receipt{at: time.Now(), done: make(chan struct{}), ttl: ttl}
	l.sent[id] = r
	l.mu.Unlock()
	r.queue, r.err = send()
	if r.err != nil {
		var e *rpc.Error
		if previous != nil && errors.As(r.err, &e) && e.Code == proto.CodeEchoUnconfirmed {
			l.mu.Lock()
			if l.sent[id] == r {
				l.sent[id] = previous // the recheck declined before replacing the ambiguous attempt
			}
			l.mu.Unlock()
		} else if ConfirmedNotDelivered(r.err) {
			l.mu.Lock()
			if l.sent[id] == r {
				delete(l.sent, id)
			}
			l.mu.Unlock()
		} else if !MaybeDelivered(r.err) {
			r.err = Uncertain(r.err)
		}
	}
	close(r.done)
	return r.queue, r.err
}

// ConfirmedNotDelivered reports whether err explicitly states that nothing reached the runtime.
func ConfirmedNotDelivered(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code != "" && DeliveredOf(re) == DeliveredNone
}

// Uncertain marks a failure while typing into the pane: the message may have arrived. A refusal (nothing delivered)
// stays one. A coded RPC failure keeps its code and data; only delivered becomes unknown so callers do not lose the
// original failure category while learning that retry replay is unsafe.
func Uncertain(err error) error {
	if err == nil {
		return nil
	}
	if ConfirmedNotDelivered(err) {
		return err
	}
	var coded *rpc.Error
	if errors.As(err, &coded) {
		out := *coded
		out.Message = err.Error()
		out.Data = mergeDeliveredUnknown(coded.Data)
		return &out
	}
	b, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
	}{DeliveredUnknown})
	return &rpc.Error{Message: err.Error(), Data: b}
}

func mergeDeliveredUnknown(data json.RawMessage) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &fields); err != nil {
			fields = map[string]json.RawMessage{}
		}
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	fields["delivered"] = json.RawMessage(`"` + DeliveredUnknown + `"`)
	out, _ := json.Marshal(fields)
	return out
}

func MaybeDelivered(err error) bool {
	var e *rpc.Error
	return errors.As(err, &e) && DeliveredOf(e) == DeliveredUnknown
}

// DeliveredOf is the delivered an RPC error's data says, "" for none.
func DeliveredOf(e *rpc.Error) string {
	var d struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(e.Data, &d)
	return d.Delivered
}
