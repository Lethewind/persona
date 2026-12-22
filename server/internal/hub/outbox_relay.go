package hub

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What a manager made while the hub was away comes with manager.outbox once it is back (docs/operations/hub-restart.md "The
// manager while the hub is away"). Each item is delivered once; its notification result accompanies the acknowledgment.
func init() {
	handleTypedBus(assistantwire.OutboxMethod, assistantwire.MethodOutbox+": ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.Outbox) (assistantwire.OutboxResult, error) {
		if h.drQuarantined() {
			return assistantwire.OutboxResult{}, &rpc.Error{Code: h.admin.dr.ErrorCode(), Message: "hub is in disaster-recovery quarantine safe mode"}
		}
		from := c.managerID()
		out := assistantwire.OutboxResult{Done: []string{}}
		for _, it := range p.Items {
			if ctx.Err() != nil {
				break // the rest come again
			}
			if it.ID != "" {
				first, release, paused := h.beginHandOver(ctx, from, it.ID)
				if paused {
					break // writes are paused: leave this and the rest for retry after resume
				}
				var delivery *pushOutcome
				var err error
				if first {
					switch {
					case it.Notification != nil:
						delivery, err = h.deliverPushFrom(from, *it.Notification)
					case len(it.Message) > 0:
						err = h.relayBroadcastFrom(from, it.Message)
					}
				}
				if it.Notification != nil {
					res := clientop.UnknownOutboxResult()
					key := from + "\x00" + it.ID
					if err == nil {
						if first {
							res = notifyAnswer(delivery)
							h.handedOver.Settle(key, res)
						} else if cached, ok := h.handedOver.Result(key, time.Now()); ok {
							res = cached
						}
					}
					out.Notifications = append(out.Notifications, assistantwire.OutboxNotificationResult{ID: assistantwire.NotificationID(it.ID), Result: res})
				}
				if err != nil {
					h.forgetHandOver(from, it.ID, release != nil)
					h.logf("outbox: [%s] %s: %v (not delivered)", from, it.ID, err)
				}
				if release != nil {
					release()
				}
			}
			out.Done = append(out.Done, it.ID) // delivered now or before, or not deliverable: not to come again
		}
		return out, nil
	})
}

const (
	handedOverFor     = clientop.OutboxTTL
	handedOverMost    = clientop.OutboxMax
	handedOverDurable = 25 * time.Hour // a 24-hour replay window plus time in transit
)

// handOverStore keeps what was handed over across hub processes (db.DB); without one (tests) it is remembered in memory only.
type handOverStore interface {
	HandOverFirst(ctx context.Context, manager, id string, keep time.Duration) (bool, error)
	HandOverForget(ctx context.Context, manager, id string) error
}

// beginHandOver records manager's item id and reports whether it is new. A durable store also acquires a write-quiesce turn.
// A store that does not answer leaves memory to decide, so the item is delivered rather than lost.
func (h *Hub) beginHandOver(ctx context.Context, manager, id string) (first bool, release func(), paused bool) {
	s, hasStore := h.store.(handOverStore)
	if hasStore {
		if !h.quiesce.begin() {
			return false, nil, true
		}
		release = h.quiesce.end
	}
	if !h.handedOver.first(manager+"\x00"+id, time.Now()) {
		if release != nil {
			release()
		}
		return false, nil, false
	}
	if hasStore {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		storeFirst, err := s.HandOverFirst(sctx, manager, id, handedOverDurable)
		cancel()
		if err == nil {
			if !storeFirst {
				release()
				return false, nil, false
			}
			return true, release, false
		}
		h.logf("outbox: [%s] %s: %v", manager, id, err)
	}
	return true, release, false
}

// forgetHandOver removes a refused delivery so a later retry can be accepted. held reports whether the caller holds the quiesce turn.
func (h *Hub) forgetHandOver(manager, id string, held bool) {
	if s, ok := h.store.(handOverStore); ok {
		if held || h.quiesce.begin() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.HandOverForget(ctx, manager, id)
			cancel()
			if !held {
				h.quiesce.end()
			}
		}
	}
	h.handedOver.forget(manager + "\x00" + id)
}

// seenItems keeps the root's existing call shape while the bounded book and result cache live in clientop.
type seenItems struct{ clientop.OutboxSeen }

func (s *seenItems) first(key string, now time.Time) bool { return s.First(key, now) }
func (s *seenItems) forget(key string)                    { s.Forget(key) }
