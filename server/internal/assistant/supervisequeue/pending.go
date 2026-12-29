package supervisequeue

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
	"slices"
	"strings"
	"sync"
	"time"
)

// EncodePending adds deadlines to the individual signal, so replacement and
// ACK discard them with that exact (slot, key). Older readers still see
// NotBefore. Keep ordinary signal encodings byte-for-byte unchanged.
func (h Hold) EncodePending(raw []byte, err error) ([]byte, error) {
	if err != nil || h.breakerUntil.IsZero() && h.retryAt.IsZero() && h.background == "" {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for name, at := range map[string]time.Time{"breaker_until": h.breakerUntil, "supervision_retry_at": h.retryAt} {
		if !at.IsZero() {
			fields[name], err = at.MarshalJSON()
			if err != nil {
				return nil, err
			}
		}
	}
	if h.background != "" {
		fields["supervision_background"], err = json.Marshal(h.background)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(fields)
}

// RestorePending reads the route and durable floors. A recipient's turn, its retry
// count and any pending timer are local to the old process.
func (h *Hold) RestorePending(raw []byte) error {
	*h = Hold{}
	if !bytes.Contains(raw, []byte(`"supervision_background"`)) && !bytes.Contains(raw, []byte(`"breaker_until"`)) && !bytes.Contains(raw, []byte(`"supervision_retry_at"`)) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if data, ok := fields["supervision_background"]; ok {
		if err := json.Unmarshal(data, &h.background); err != nil {
			return err
		}
	}
	for name, dst := range map[string]*time.Time{"breaker_until": &h.breakerUntil, "supervision_retry_at": &h.retryAt} {
		if data, ok := fields[name]; ok {
			if err := json.Unmarshal(data, dst); err != nil {
				return err
			}
		}
	}
	return nil
}

// StaleStop compares the sorted machine/session@time evidence emitted by
// AllStoppedSummary. A changed membership or crossed clocks require a fresh
// check before replacement. Never compare RFC3339Nano strings lexicographically.
func StaleStop(next, current string, predecessors []string) bool {
	if next == current || current == "" {
		return false
	}
	if slices.Contains(predecessors, next) {
		return true
	}
	a, b := strings.Split(next, "|"), strings.Split(current, "|")
	if len(a) != len(b) {
		return false
	}
	older := false
	for i, part := range a {
		j := strings.LastIndexByte(part, '@')
		if j < 1 || strings.LastIndexByte(b[i], '@') != j || b[i][:j] != part[:j] {
			return false
		}
		at, err := time.Parse(time.RFC3339Nano, part[j+1:])
		prev, prevErr := time.Parse(time.RFC3339Nano, b[i][j+1:])
		if err != nil || prevErr != nil || at.After(prev) {
			return false
		}
		older = older || at.Before(prev)
	}
	return older
}

// MayReplaceStop orders comparable snapshots without a read. Changed
// membership and crossed clocks can only win with current evidence.
func MayReplaceStop(next, current string, predecessors []string, verified bool) bool {
	if current == "" || next == current {
		return true
	}
	if StaleStop(next, current, predecessors) {
		return false
	}
	return verified || StaleStop(current, next, nil)
}

// RecordPredecessors carries the durable lineage through a re-observation
// or a failed replacement without making the winning key its own ancestor.
func RecordPredecessors(key string, prior []string, old string, history []string) []string {
	var keys []string
	for _, k := range slices.Concat(history, prior, []string{old}) {
		if k != "" && k != key && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// PendingRetirements remembers failed deletions independently from delivery
// attempts. The caller serializes changes with the pending book. Retries
// apply a key-scoped delta to the latest outbox, never a saved snapshot.
type PendingRetirements[S any] struct {
	waiting map[[2]string]retirement[S]
}

type retirement[S any] struct {
	signal S
	at     time.Time
}

func (r *PendingRetirements[S]) Defer(id, key string, s S, at time.Time) {
	if r.waiting == nil {
		r.waiting = make(map[[2]string]retirement[S])
	}
	r.waiting[[2]string{id, key}] = retirement[S]{s, at}
}

func (r *PendingRetirements[S]) Retry(now time.Time, delay time.Duration, remove func([]S) bool, arm func(time.Time)) {
	for k, item := range r.waiting {
		if !now.Before(item.at) {
			if remove([]S{item.signal}) {
				delete(r.waiting, k)
				continue
			}
			item.at = now.Add(delay)
			r.waiting[k] = item
		}
		arm(item.at)
	}
}

// Supersede cancels an old deletion when a fresh stretch reuses its slot.
func (r *PendingRetirements[S]) Supersede(id, key string) {
	delete(r.waiting, [2]string{id, key})
}

// A queued withdrawal needs the exact reservation that admitted this
// copy. A confirmed fingerprint has already cleared its reservation key.
func OwnsReservation(key, hash string, generation time.Time, reserved, digest string, at time.Time) bool {
	return key != "" && key == reserved && hash == digest && !generation.IsZero() && generation.Equal(at)
}

// NextReservation also distinguishes two sends in one clock tick.
func NextReservation(now, previous, latest time.Time) time.Time {
	return laterReportTime(now.UTC(), laterReportTime(previous, latest).Add(time.Nanosecond))
}

// Checkpoint writes an isolated snapshot without holding the queue lock.
// A conflicting revision forces a reload on the next pass. A legacy store
// with no revision support needs the newer state republished if a concurrent
// commit overtook this write.
func Checkpoint(ctx context.Context, mu sync.Locker, store roundbind.RoundStore, key string, snapshot any, rev *int64, stamp *uint64, loaded *bool, republish func() error) (bool, error) {
	if store == nil {
		return true, nil
	}
	revision, prior := *rev, *stamp
	cas, versioned := store.(roundbind.RevisionStore)
	mu.Unlock()
	var saved bool
	var err error
	next := revision
	if versioned {
		next, saved, err = cas.CompareSettingRevision(ctx, key, revision, snapshot)
	} else {
		err = store.PutSetting(ctx, key, snapshot)
		saved = err == nil
	}
	mu.Lock()
	if err != nil {
		return false, err
	}
	if !versioned && saved && prior != *stamp && *loaded {
		return false, republish()
	}
	if !*loaded || revision != *rev || prior != *stamp || !saved {
		if versioned && !saved && *rev == revision {
			*loaded = false
		}
		return false, nil
	}
	*stamp++
	*rev = next
	return true, nil
}

// PublishRetirements applies the CAS winner to the local gather under
// both locks. A matching key alone gives no authority over a handoff.
func PublishRetirements[S any](pending, committed map[string]S, list []S, identity func(S) (string, string), stop func(S) bool, same func(S, S) bool, restore func(S)) {
	for _, ack := range list {
		if !stop(ack) {
			continue
		}
		id, key := identity(ack)
		if row, ok := committed[id]; ok {
			if _, current := identity(row); key == current && !same(row, ack) {
				pending[id] = row
				restore(row)
			}
		}
	}
}

// Ack removes the exact queued or delivered job and trims only that key
// from the lineage of a replacement.
func Ack[S any](pending map[string]S, list []S, identity func(S) (string, string), same func(S, S) bool, remove func(S, []string) S) {
	for _, g := range list {
		id, key := identity(g)
		if cur, ok := pending[id]; ok {
			if _, current := identity(cur); current == key {
				if same(cur, g) {
					delete(pending, id)
				}
			} else {
				pending[id] = remove(cur, []string{key})
			}
		}
	}
}

// ApplyBacklog keeps the earliest queue times and the original decision
// clock even when the oldest live content came from an absorbed message.
func ApplyBacklog[R, C any](next *db.RelayMessage[R, C], meta BacklogMeta, wasUrgent bool, now time.Time) {
	if !meta.queuedAt.IsZero() {
		next.QueuedAt, next.Depth = meta.queuedAt, meta.depth
	}
	if !meta.at.IsZero() {
		next.At = meta.at
	}
	if !next.Urgent {
		next.DecisionAt = time.Time{}
	} else if !meta.decisionAt.IsZero() {
		next.DecisionAt = meta.decisionAt
	} else if next.DecisionAt.IsZero() && !wasUrgent {
		next.DecisionAt = now.UTC()
	}
}
