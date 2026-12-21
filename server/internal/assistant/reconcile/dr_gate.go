package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DRQuarantineReader reads the singleton manager_dr_quarantine row.
type DRQuarantineReader interface {
	GetManagerDRQuarantine(ctx context.Context) (db.DRQuarantine, error)
}

var _ DRQuarantineReader = (*db.DB)(nil)

// DRGate tracks fail-closed Manager disaster-recovery quarantine state across both
// the local manager_dr_quarantine table and Hub Hello.Assistant.DRQuarantine updates.
type DRGate struct {
	local atomic.Bool
	hub   atomic.Bool
}

// Active reports whether DR quarantine safe mode is currently enforced.
func (g *DRGate) Active() bool { return g != nil && (g.local.Load() || g.hub.Load()) }

// LoadLocal reads manager_dr_quarantine from store and fails closed on read errors.
func (g *DRGate) LoadLocal(ctx context.Context, store any, logf func(string, ...any)) bool {
	if g == nil {
		return false
	}
	r, ok := store.(DRQuarantineReader)
	if !ok {
		return g.local.Load()
	}
	q, err := r.GetManagerDRQuarantine(ctx)
	if err != nil {
		g.local.Store(true)
		if logf != nil {
			logf("dr: manager startup quarantine fail-closed: %v", err)
		}
		return true
	}
	g.local.Store(q.Active)
	if q.Active && logf != nil {
		logf("dr: manager quarantine active (cause=%s promote_ref=%s)", q.Cause, q.PromoteRef)
	}
	return q.Active
}

// SyncFromHub updates the Hub-signaled DR quarantine flag. When Hub clears DR quarantine,
// SyncFromHub re-reads manager_dr_quarantine from store so hot-unquarantine resumes only
// once the database row is also inactive. Returns true when Active() changed.
func (g *DRGate) SyncFromHub(ctx context.Context, store any, hubQuarantine bool, logf func(string, ...any)) bool {
	if g == nil {
		return false
	}
	was := g.Active()
	g.hub.Store(hubQuarantine)
	if !hubQuarantine && g.local.Load() {
		g.LoadLocal(ctx, store, logf)
	}
	return g.Active() != was
}

// SetLocal overrides local quarantine state (intended for deterministic unit tests).
func (g *DRGate) SetLocal(active bool) {
	if g != nil {
		g.local.Store(active)
	}
}

// SetHub overrides Hub-signaled quarantine state (intended for deterministic unit tests).
func (g *DRGate) SetHub(active bool) {
	if g != nil {
		g.hub.Store(active)
	}
}

// SelectOutboxBatch filters one page of manager_outbox rows into wire items to send and stale item IDs to drop.
func SelectOutboxBatch(
	items []db.OutboxItem,
	now time.Time,
	pushKeep, broadcastKeep time.Duration,
	maxBytes int,
	pushKind, broadcastKind string,
	prevSyncErr error,
	activeSync func() (map[string]bool, error),
	preparePush func(n assistantwire.Notification) (assistantwire.Notification, bool),
	deletedBroadcast func(body []byte) (bool, error),
) (send []assistantwire.OutboxItem, stale []string, after int64, syncErr error, err error) {
	syncErr = prevSyncErr
	var validSync map[string]bool
	size := 0
	for _, it := range items {
		if size+len(it.Body) > maxBytes && len(send) > 0 {
			break
		}
		after = it.Seq
		keepFor := pushKeep
		if it.Kind == broadcastKind {
			keepFor = broadcastKeep
		}
		if now.Sub(it.CreatedAt) > keepFor {
			stale = append(stale, it.ID)
			continue
		}
		w := assistantwire.OutboxItem{ID: it.ID, At: it.CreatedAt}
		if it.Kind == pushKind {
			var n assistantwire.Notification
			if json.Unmarshal(it.Body, &n) != nil {
				stale = append(stale, it.ID)
				continue
			}
			if strings.HasPrefix(it.ID, connectorwire.SyncNoticePrefix) {
				if validSync == nil && syncErr == nil {
					validSync, syncErr = activeSync()
				}
				if syncErr != nil {
					continue
				}
				if !validSync[it.ID] {
					stale = append(stale, it.ID)
					continue
				}
			}
			var deliver bool
			n, deliver = preparePush(n)
			if !deliver {
				stale = append(stale, it.ID)
				continue
			}
			w.Notification = &n
		} else {
			discard, dErr := deletedBroadcast(it.Body)
			if dErr != nil {
				return nil, nil, after, syncErr, dErr
			}
			if discard {
				stale = append(stale, it.ID)
				continue
			}
			w.Message = json.RawMessage(it.Body)
		}
		size += len(it.Body)
		send = append(send, w)
	}
	return send, stale, after, syncErr, nil
}

// CheckDeletedBroadcast reports whether raw is a conversation-content broadcast whose conversation was deleted.
func CheckDeletedBroadcast(raw []byte, isContentEvent func(string) bool, available func(conv string) error) (bool, error) {
	var event struct {
		Event        string `json:"type"`
		Conversation string `json:"conversation"`
	}
	if json.Unmarshal(raw, &event) != nil || !isContentEvent(event.Event) || available == nil {
		return false, nil
	}
	err := available(event.Conversation)
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == "conversation_deleted" {
		return true, nil
	}
	return false, err
}
