package agentwait

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HandledBook tracks handled/retracted agent_send wake timestamps and epoch under the caller's mutex.
type HandledBook struct {
	epoch               uint64
	handledAt           map[[3]string]time.Time
	todoHandledAt       map[[2]string]time.Time
	retracted           map[[2]string]time.Time
	pendingRetractTodos map[string]time.Time
}

func (b *HandledBook) NextEpoch() uint64 {
	b.epoch++
	return b.epoch
}

// ObserveEpoch raises the sequence to include an epoch recovered from another manager or snapshot.
func (b *HandledBook) ObserveEpoch(epoch uint64) {
	if epoch > b.epoch {
		b.epoch = epoch
	}
}

// ObserveWakeKey includes every numeric epoch in a wake key, including a narrowed suffix.
func (b *HandledBook) ObserveWakeKey(key string) {
	parts := strings.FieldsFunc(key, func(r rune) bool { return r == '@' || r == '~' })
	if len(parts) < 2 {
		return
	}
	for _, part := range parts[1:] {
		if epoch, err := strconv.ParseUint(part, 10, 64); err == nil {
			b.ObserveEpoch(epoch)
		}
	}
}

// ObserveWakeKeys includes every epoch in a restored signal-ID to wake-key map.
func (b *HandledBook) ObserveWakeKeys(keys map[string]string) {
	for _, key := range keys {
		b.ObserveWakeKey(key)
	}
}

func (b *HandledBook) MarkRetracted(id, key string, at time.Time) {
	if key == "" {
		return
	}
	if b.retracted == nil {
		b.retracted = map[[2]string]time.Time{}
	}
	if at.IsZero() {
		at = time.Now()
	}
	k := [2]string{id, key}
	if prev, ok := b.retracted[k]; !ok || at.After(prev) {
		b.retracted[k] = at
	}
}

func (b *HandledBook) IsRetracted(id, key string) bool {
	if key == "" || len(b.retracted) == 0 {
		return false
	}
	_, ok := b.retracted[[2]string{id, key}]
	return ok
}

func (b *HandledBook) RecordHandled(supervisor, machine, session string, at time.Time) {
	if supervisor == "" || machine == "" || session == "" {
		return
	}
	if b.handledAt == nil {
		b.handledAt = map[[3]string]time.Time{}
	}
	k := [3]string{supervisor, machine, session}
	if prev, ok := b.handledAt[k]; !ok || at.After(prev) {
		b.handledAt[k] = at
	}
}

func (b *HandledBook) RecordTodoHandled(supervisor, todo string, at time.Time) {
	if todo == "" {
		return
	}
	if b.todoHandledAt == nil {
		b.todoHandledAt = map[[2]string]time.Time{}
	}
	k := [2]string{supervisor, todo}
	if prev, ok := b.todoHandledAt[k]; !ok || at.After(prev) {
		b.todoHandledAt[k] = at
	}
}

func (b *HandledBook) IsTodoHandled(supervisor, todo string, signalAt time.Time) bool {
	if todo == "" || len(b.todoHandledAt) == 0 {
		return false
	}
	if at, ok := b.todoHandledAt[[2]string{"", todo}]; ok && !at.Before(signalAt) {
		return true
	}
	if supervisor != "" {
		if at, ok := b.todoHandledAt[[2]string{supervisor, todo}]; ok && !at.Before(signalAt) {
			return true
		}
	}
	return false
}

func (b *HandledBook) TargetHandled(supervisor, machine, session string, signalAt, sentAt, settledAt time.Time) bool {
	if supervisor == "" || len(b.handledAt) == 0 {
		return false
	}
	at, ok := b.handledAt[[3]string{supervisor, machine, session}]
	if !ok {
		return false
	}
	if !sentAt.IsZero() && at.Before(sentAt) {
		return false
	}
	if settledAt.IsZero() {
		settledAt = signalAt
	}
	return !at.Before(settledAt)
}

func (b *HandledBook) AllRefsHandled(supervisor string, signalAt time.Time, refs [][2]string) bool {
	if supervisor == "" || len(refs) == 0 || len(b.handledAt) == 0 {
		return false
	}
	for _, r := range refs {
		at, ok := b.handledAt[[3]string{supervisor, r[0], r[1]}]
		if !ok || at.Before(signalAt) {
			return false
		}
	}
	return true
}

func (b *HandledBook) MarkPendingRetractTodo(todo string, at time.Time) {
	if todo == "" {
		return
	}
	if b.pendingRetractTodos == nil {
		b.pendingRetractTodos = map[string]time.Time{}
	}
	if prev, ok := b.pendingRetractTodos[todo]; !ok || at.After(prev) {
		b.pendingRetractTodos[todo] = at
	}
}

func (b *HandledBook) TakePendingRetractTodos() map[string]time.Time {
	if len(b.pendingRetractTodos) == 0 {
		return nil
	}
	pending := b.pendingRetractTodos
	b.pendingRetractTodos = nil
	return pending
}

func (b *HandledBook) RetargetTodo(oldSup, newSup, todo string) {
	oldKey, newKey := [2]string{oldSup, todo}, [2]string{newSup, todo}
	if oldKey == newKey {
		return
	}
	if at, ok := b.todoHandledAt[oldKey]; ok {
		delete(b.todoHandledAt, oldKey)
		if prev, exists := b.todoHandledAt[newKey]; !exists || at.After(prev) {
			if b.todoHandledAt == nil {
				b.todoHandledAt = map[[2]string]time.Time{}
			}
			b.todoHandledAt[newKey] = at
		}
	}
}

func (b *HandledBook) Prune(now time.Time, ttl time.Duration) {
	pruneOlder(b.handledAt, now, ttl)
	pruneOlder(b.todoHandledAt, now, ttl)
	pruneOlder(b.retracted, now, ttl)
	pruneOlder(b.pendingRetractTodos, now, ttl)
}

func pruneOlder[K comparable](m map[K]time.Time, now time.Time, ttl time.Duration) {
	for k, at := range m {
		if now.Sub(at) >= ttl {
			delete(m, k)
		}
	}
}

type handledBookWire struct {
	Epoch   uint64               `json:"epoch,omitempty"`
	Handled map[string]time.Time `json:"handled,omitempty"`
	Todos   map[string]time.Time `json:"todos,omitempty"`
	Retract map[string]time.Time `json:"retract,omitempty"`
	Pend    map[string]time.Time `json:"pend,omitempty"`
}

func packParts(parts ...string) string {
	b, _ := json.Marshal(parts)
	return string(b)
}

func unpackParts(s string, n int) ([]string, bool) {
	var p []string
	if err := json.Unmarshal([]byte(s), &p); err != nil || len(p) != n {
		return nil, false
	}
	return p, true
}

func capTimeMap(m map[string]time.Time, limit int) map[string]time.Time {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]time.Time, min(len(m), limit))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if len(out) >= limit {
			break
		}
		out[k] = m[k].UTC()
	}
	return out
}

// HandoverSnapshot encodes b's live entries (pruned by ttl, capped at limit) as JSON bytes.
func (b *HandledBook) HandoverSnapshot(now time.Time, ttl time.Duration, limit int) ([]byte, error) {
	b.Prune(now, ttl)
	w := handledBookWire{Epoch: b.epoch}
	if len(b.handledAt) > 0 {
		m := make(map[string]time.Time, len(b.handledAt))
		for k, at := range b.handledAt {
			m[packParts(k[0], k[1], k[2])] = at
		}
		w.Handled = capTimeMap(m, limit)
	}
	if len(b.todoHandledAt) > 0 {
		m := make(map[string]time.Time, len(b.todoHandledAt))
		for k, at := range b.todoHandledAt {
			m[packParts(k[0], k[1])] = at
		}
		w.Todos = capTimeMap(m, limit)
	}
	if len(b.retracted) > 0 {
		m := make(map[string]time.Time, len(b.retracted))
		for k, at := range b.retracted {
			m[packParts(k[0], k[1])] = at
		}
		w.Retract = capTimeMap(m, limit)
	}
	if len(b.pendingRetractTodos) > 0 {
		w.Pend = capTimeMap(b.pendingRetractTodos, limit)
	}
	return json.Marshal(w)
}

// HandoverRestore merges JSON bytes produced by HandoverSnapshot into b and prunes expired entries.
func (b *HandledBook) HandoverRestore(raw []byte, now time.Time, ttl time.Duration) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var w handledBookWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	b.epoch = max(b.epoch, w.Epoch)
	for hk, at := range w.Handled {
		if p, ok := unpackParts(hk, 3); ok {
			b.RecordHandled(p[0], p[1], p[2], at)
		}
	}
	for tk, at := range w.Todos {
		if p, ok := unpackParts(tk, 2); ok {
			b.RecordTodoHandled(p[0], p[1], at)
		}
	}
	for rk, at := range w.Retract {
		if p, ok := unpackParts(rk, 2); ok {
			b.MarkRetracted(p[0], p[1], at)
		}
	}
	for todo, at := range w.Pend {
		b.MarkPendingRetractTodo(todo, at)
	}
	b.Prune(now, ttl)
	return nil
}
