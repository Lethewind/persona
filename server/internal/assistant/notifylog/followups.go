package notifylog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	deliveryFollowupTurnTTL = 30 * time.Minute
	feishuCopiedMaxAge      = 15 * time.Minute
	p0FallbackClaimMaxAge   = 24 * time.Hour
	followupHandoverMaxKeys = 1024
)

type deliveryFollowupTurn struct {
	sentAt  time.Time
	started bool
	endedAt time.Time
}

// FollowupBook tracks bounded in-memory push-delivery-failure follow-up turns, Feishu copy marks,
// and P0 Feishu fallback claims, with versioned Class-C handover snapshot/restore support.
type FollowupBook struct {
	mu                sync.Mutex
	turns             map[string]*deliveryFollowupTurn
	feishuCopied      map[string]time.Time
	p0FallbackClaimed map[string]time.Time
}

// MarkTurnSent marks session as entering a turn woken by a push-delivery-failure follow-up
// and returns a rollback closure that clears this exact mark if delivery fails before start.
func (f *FollowupBook) MarkTurnSent(session string, now time.Time) func() {
	if session == "" {
		return func() {}
	}
	now = now.UTC()
	mark := &deliveryFollowupTurn{sentAt: now}
	f.mu.Lock()
	if f.turns == nil {
		f.turns = map[string]*deliveryFollowupTurn{}
	}
	prev := f.turns[session]
	f.turns[session] = mark
	f.pruneTurnsLocked(now)
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.turns[session] != mark || mark.started {
			return
		}
		if prev != nil {
			f.turns[session] = prev
		} else {
			delete(f.turns, session)
		}
	}
}

func (f *FollowupBook) TurnStarted(session string, newTurn bool) {
	if session == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.turns[session]
	if t == nil {
		return
	}
	switch {
	case !t.started && t.endedAt.IsZero():
		t.started = true
	case !t.endedAt.IsZero() && newTurn:
		delete(f.turns, session)
	}
}

func (f *FollowupBook) ClearTurn(session string) {
	if session == "" {
		return
	}
	f.mu.Lock()
	delete(f.turns, session)
	f.mu.Unlock()
}

func (f *FollowupBook) InTurn(session string, now time.Time) bool {
	if session == "" {
		return false
	}
	now = now.UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.turns[session]
	if t == nil || !t.endedAt.IsZero() {
		return false
	}
	if now.Sub(t.sentAt) > deliveryFollowupTurnTTL {
		delete(f.turns, session)
		return false
	}
	return true
}

func (f *FollowupBook) pruneTurnsLocked(now time.Time) {
	cutoff := now.Add(-deliveryFollowupTurnTTL)
	for sid, t := range f.turns {
		if t == nil || t.sentAt.Before(cutoff) {
			delete(f.turns, sid)
		}
	}
}

func (f *FollowupBook) MarkFeishuCopied(notifID string, now time.Time) {
	if notifID == "" {
		return
	}
	now = now.UTC()
	f.mu.Lock()
	if f.feishuCopied == nil {
		f.feishuCopied = map[string]time.Time{}
	}
	f.feishuCopied[notifID] = now
	cutoff := now.Add(-feishuCopiedMaxAge)
	for id, at := range f.feishuCopied {
		if at.Before(cutoff) {
			delete(f.feishuCopied, id)
		}
	}
	f.mu.Unlock()
}

func (f *FollowupBook) FeishuCopied(notifID string, now time.Time) bool {
	if notifID == "" {
		return false
	}
	now = now.UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.feishuCopied[notifID]
	if !ok {
		return false
	}
	if now.Sub(at) > feishuCopiedMaxAge {
		delete(f.feishuCopied, notifID)
		return false
	}
	return true
}

func (f *FollowupBook) ClaimP0Fallback(key string, now time.Time) bool {
	if key == "" {
		return false
	}
	now = now.UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.p0FallbackClaimed == nil {
		f.p0FallbackClaimed = map[string]time.Time{}
	}
	cutoff := now.Add(-p0FallbackClaimMaxAge)
	for k, at := range f.p0FallbackClaimed {
		if at.Before(cutoff) {
			delete(f.p0FallbackClaimed, k)
		}
	}
	if _, exists := f.p0FallbackClaimed[key]; exists {
		return false
	}
	f.p0FallbackClaimed[key] = now
	return true
}

// P0FallbackKey derives the stable idempotency key for a P0 Feishu bot fallback DM.
func P0FallbackKey(id assistantwire.NotificationID, pushID assistantwire.PushID) string {
	raw := string(id)
	if raw == "" {
		raw = string(pushID)
	}
	sum := sha256.Sum256([]byte("p0fb\x00" + raw))
	return "p0fb_" + hex.EncodeToString(sum[:16])
}

type followupTurnWire struct {
	SentAt  time.Time `json:"sent_at"`
	Started bool      `json:"started,omitempty"`
	EndedAt time.Time `json:"ended_at,omitzero"`
}

type followupSnapV1 struct {
	Turns  map[string]followupTurnWire `json:"turns,omitempty"`
	Copied map[string]time.Time        `json:"copied,omitempty"`
	Claims map[string]time.Time        `json:"claims,omitempty"`
}

// HandoverSnapshot encodes unexpired follow-up turns, Feishu copy marks, and P0 fallback claims.
func (f *FollowupBook) HandoverSnapshot(_ context.Context) (int, []byte, error) {
	now := time.Now().UTC()
	f.mu.Lock()
	f.pruneTurnsLocked(now)
	snap := followupSnapV1{}
	if len(f.turns) > 0 {
		snap.Turns = make(map[string]followupTurnWire, min(len(f.turns), followupHandoverMaxKeys))
		for _, k := range slices.Sorted(maps.Keys(f.turns)) {
			if len(snap.Turns) >= followupHandoverMaxKeys {
				break
			}
			if t := f.turns[k]; t != nil {
				snap.Turns[k] = followupTurnWire{SentAt: t.sentAt.UTC(), Started: t.started, EndedAt: t.endedAt.UTC()}
			}
		}
	}
	pruneCopy := func(src map[string]time.Time, age time.Duration) map[string]time.Time {
		cut := now.Add(-age)
		out := map[string]time.Time{}
		for _, k := range slices.Sorted(maps.Keys(src)) {
			if len(out) >= followupHandoverMaxKeys {
				break
			}
			if at := src[k]; !at.Before(cut) {
				out[k] = at.UTC()
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	snap.Copied = pruneCopy(f.feishuCopied, feishuCopiedMaxAge)
	snap.Claims = pruneCopy(f.p0FallbackClaimed, p0FallbackClaimMaxAge)
	f.mu.Unlock()
	raw, err := json.Marshal(snap)
	return 1, raw, err
}

// HandoverRestore merges unexpired follow-up state from a verified handover snapshot payload.
func (f *FollowupBook) HandoverRestore(_ context.Context, version int, payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	if version != 1 {
		return fmt.Errorf("notif_followups: unsupported version %d", version)
	}
	var snap followupSnapV1
	if err := json.Unmarshal(payload, &snap); err != nil {
		return err
	}
	now := time.Now().UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, t := range snap.Turns {
		if now.Sub(t.SentAt) <= deliveryFollowupTurnTTL {
			if f.turns == nil {
				f.turns = map[string]*deliveryFollowupTurn{}
			}
			f.turns[k] = &deliveryFollowupTurn{sentAt: t.SentAt.UTC(), started: t.Started, endedAt: t.EndedAt.UTC()}
		}
	}
	for k, at := range snap.Copied {
		if now.Sub(at) <= feishuCopiedMaxAge {
			if f.feishuCopied == nil {
				f.feishuCopied = map[string]time.Time{}
			}
			f.feishuCopied[k] = at.UTC()
		}
	}
	for k, at := range snap.Claims {
		if now.Sub(at) <= p0FallbackClaimMaxAge {
			if f.p0FallbackClaimed == nil {
				f.p0FallbackClaimed = map[string]time.Time{}
			}
			f.p0FallbackClaimed[k] = at.UTC()
		}
	}
	return nil
}
