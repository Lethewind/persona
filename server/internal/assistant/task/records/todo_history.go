package records

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type TodoReader interface {
	TodoDetailsByID(context.Context, []string) ([]db.TodoDetail, error)
}

var _ TodoReader = (*db.DB)(nil)

type headerOnlyCtxKey struct{}

// WithHeaderOnly marks a read context so cold closed rows use only their in-memory
// headers and skip TodoDetailsByID database lookups.
func WithHeaderOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, headerOnlyCtxKey{}, true)
}

// HeaderOnly reports whether ctx skips cold closed TodoDetailsByID hydration.
func HeaderOnly(ctx context.Context) bool {
	on, _ := ctx.Value(headerOnlyCtxKey{}).(bool)
	return on
}

// TodoHistory keeps only the identifiers of closed rows whose details are
// absent from the book. The book lock protects membership, never database I/O.
type TodoHistory[T any] struct {
	reader   TodoReader
	decode   func(db.TodoSupervisionRow) *T
	cutoff   time.Time
	cold     map[string]bool
	written  map[string]bool // notes published independently of the ledger
	handoffs map[string]*T   // minimal retained handoff records for cold parents, keyed by parent id
	historyCache[todoDetail[T]]
	states    historyCache[todoState] // every to-do's, open ones too (States)
	statesSeq todoStateSeqTracker     // monotonic todo_list_seq validation for steady-state States fast-path
}

type todoDetail[T any] struct {
	notes  string
	ledger *T
}

func NewTodoHistory[T any](store any, decode func(db.TodoSupervisionRow) *T) *TodoHistory[T] {
	reader, ok := store.(TodoReader)
	if !ok {
		return nil
	}
	return &TodoHistory[T]{reader: reader, decode: decode, cutoff: time.Now().Add(-7 * 24 * time.Hour), cold: map[string]bool{},
		historyCache: historyCache[todoDetail[T]]{limit: todoHistoryBytes}, states: historyCache[todoState]{limit: briefHistoryBytes}}
}

// Index is called for terminal rows only. A failed start can still be open.
func (h *TodoHistory[T]) Index(id string, done time.Time) bool {
	if h == nil || !done.Before(h.cutoff) {
		return false
	}
	h.cold[id] = true
	return true
}

// Promote is called before publishing a committed write or deletion. A
// racing batch can still keep what it read but cannot replace a live book row.
func (h *TodoHistory[T]) Promote(id string) {
	if h != nil {
		delete(h.cold, id)
		delete(h.written, id)
		delete(h.handoffs, id)
		h.drop(id)
	}
}

// SetHandoff stores a minimal handoff record for a cold parent under the book lock.
func (h *TodoHistory[T]) SetHandoff(id string, v *T) {
	if h == nil {
		return
	}
	if v == nil {
		delete(h.handoffs, id)
		return
	}
	if h.handoffs == nil {
		h.handoffs = map[string]*T{}
	}
	h.handoffs[id] = v
}

// VisitHandoffs iterates retained cold-parent handoff records under the caller's book lock.
func (h *TodoHistory[T]) VisitHandoffs(fn func(parentID string, v *T)) {
	if h == nil {
		return
	}
	for id, v := range h.handoffs {
		if v != nil {
			fn(id, v)
		}
	}
}

func (h *TodoHistory[T]) Cold(id string) bool { return h != nil && h.cold[id] }

// HasCold reports whether any closed row currently relies on cold detail hydration.
func (h *TodoHistory[T]) HasCold() bool { return h != nil && len(h.cold) > 0 }

// RowWritten also covers metadata-only writes that did not need the old
// ledger. Keep it retrievable but never restore notes over a committed edit.
func (h *TodoHistory[T]) RowWritten(id string, hasLedger bool) {
	if !h.Cold(id) {
		return
	}
	if !hasLedger {
		h.Promote(id)
		return
	}
	if h.written == nil {
		h.written = map[string]bool{}
	}
	h.written[id] = true
}

func (h *TodoHistory[T]) load(ctx context.Context, reader TodoReader, ids []string, keep keepRecord[todoDetail[T]]) error {
	rows, err := reader.TodoDetailsByID(ctx, ids)
	if err != nil {
		return err
	}
	for _, row := range rows {
		d := &todoDetail[T]{notes: row.Notes}
		if len(row.Ledger) > 0 {
			var r db.TodoSupervisionRow
			if json.Unmarshal(row.Ledger, &r) != nil || r.TodoID != row.ID {
				continue
			}
			r.Criteria = db.AlignTodoCriteria(r.DoneWhen, r.Criteria)
			d.ledger = h.decode(r)
			if d.ledger == nil {
				continue
			}
		}
		keep(row.ID, d, len(row.Notes)+len(row.Ledger))
	}
	return nil
}

// BatchLocked preselects only cold candidates. On return the caller holds
// the same read lock, and must apply the result to current rows only.
func (h *TodoHistory[T]) BatchLocked(ctx context.Context, mu *sync.RWMutex, selected map[string]bool, keep func(string) bool, tx ...TodoReader) (map[string]*todoDetail[T], error) {
	if h == nil || len(h.cold) == 0 || HeaderOnly(ctx) {
		return nil, nil
	}
	scan := h.cold
	if selected != nil && len(selected) < len(scan) {
		scan = selected
	}
	var ids []string
	for id := range scan {
		if _, ok := selected[id]; (selected == nil || ok) && h.cold[id] && (keep == nil || keep(id)) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	mu.RUnlock()
	reader := h.reader
	if len(tx) != 0 {
		reader = tx[0]
	}
	// a transaction may read what it never commits
	batch, err := h.fetch(ctx, ids, len(tx) == 0, func(ctx context.Context, missing []string, keep keepRecord[todoDetail[T]]) error {
		return h.load(ctx, reader, missing, keep)
	})
	mu.RLock()
	if err != nil {
		for _, id := range ids {
			if h.cold[id] && (keep == nil || keep(id)) {
				return nil, err
			}
		}
	}
	return batch, nil
}

// Detail ignores stale cache hits for promoted rows. False skips only a
// missing or corrupt record, without hiding unrelated rows in a batch.
func (h *TodoHistory[T]) Detail(id string, batch map[string]*todoDetail[T], notes *string, ledger **T) bool {
	if h == nil || !h.cold[id] {
		return true
	}
	d := batch[id]
	if d == nil || (*ledger != nil && d.ledger == nil) {
		return false
	}
	if !h.written[id] {
		*notes = d.notes
	}
	*ledger = d.ledger
	return true
}

// WarmLocked restores the whole value before a writer can edit its ledger.
// A failure must never let a summary overwrite the durable history.
func (h *TodoHistory[T]) WarmLocked(ctx context.Context, mu *sync.RWMutex, id string, apply func(string, *T, bool) bool) error {
	if h == nil || !h.cold[id] {
		return nil
	}
	mu.Unlock()
	batch, err := h.fetch(ctx, []string{id}, true, func(ctx context.Context, missing []string, keep keepRecord[todoDetail[T]]) error {
		return h.load(ctx, h.reader, missing, keep)
	})
	mu.Lock()
	if !h.cold[id] {
		return nil
	}
	if err != nil {
		return err
	}
	d := batch[id]
	if d == nil || !apply(d.notes, d.ledger, !h.written[id]) {
		return fmt.Errorf("cannot load historical to-do %q", id)
	}
	h.Promote(id)
	return nil
}

// SelectLocked projects the requested IDs directly for a neighborhood read.
// A nil selection scans the book. Never retain a pointer to a mutable book row.
func SelectLocked[T, R any](rows map[string]*T, ids map[string]bool, keep func(*T) bool, project func(*T) (R, bool)) []R {
	n := len(rows)
	if ids != nil {
		n = min(n, len(ids))
	}
	if keep != nil {
		n = 0
	}
	out := make([]R, 0, n)
	add := func(t *T) {
		if t != nil && (keep == nil || keep(t)) {
			if v, ok := project(t); ok {
				out = append(out, v)
			}
		}
	}
	if ids != nil {
		for id := range ids {
			add(rows[id])
		}
	} else {
		for _, t := range rows {
			add(t)
		}
	}
	return out
}

// SelectMergedLocked projects hot and extra rows without mutating either map, with hot taking
// precedence over extra when an ID appears in both.
func SelectMergedLocked[T, R any](hot, extra map[string]*T, ids map[string]bool, keep func(*T) bool, project func(*T) (R, bool)) []R {
	if len(extra) == 0 {
		return SelectLocked(hot, ids, keep, project)
	}
	n := len(hot) + len(extra)
	if ids != nil {
		n = min(n, len(ids))
	}
	if keep != nil {
		n = 0
	}
	out := make([]R, 0, n)
	add := func(t *T) {
		if t != nil && (keep == nil || keep(t)) {
			if v, ok := project(t); ok {
				out = append(out, v)
			}
		}
	}
	if ids != nil {
		for id := range ids {
			if t := hot[id]; t != nil {
				add(t)
			} else {
				add(extra[id])
			}
		}
		return out
	}
	for _, t := range hot {
		add(t)
	}
	for id, t := range extra {
		if hot[id] == nil {
			add(t)
		}
	}
	return out
}
