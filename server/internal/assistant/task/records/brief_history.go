package records

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const historyLimit = 256

// BriefStore is what the briefs keep in the database; a store without it keeps them in memory only.
type BriefStore interface {
	ListTaskBriefs(ctx context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error)
	CreateTaskBrief(ctx context.Context, r db.TaskBriefRow) (bool, error)
	PutTaskBriefState(ctx context.Context, id string, state json.RawMessage, at time.Time) (bool, error)
	LinkTaskBriefTodo(ctx context.Context, l db.TaskBriefTodoRow) (bool, error)
	UnlinkTaskBriefTodo(ctx context.Context, todoID string) error
}

var _ BriefStore = (*db.DB)(nil)

type briefReader interface {
	TaskBriefWindow(context.Context, time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error)
	TaskBriefsByID(context.Context, []string) ([]db.TaskBriefRow, error)
}

// BriefHistory indexes cold briefs for lists and access checks. Details are read
// on demand. The book lock protects decoded values, including after a writer
// promotes a value into the live book. The cache lock protects membership only.
type BriefHistory[T any] struct {
	headers map[string]db.TaskBriefHeader
	reader  briefReader
	decode  func(db.TaskBriefRow) *T

	historyCache[T]
}

// historyCache holds immutable read-through values. Large scans bypass admission.
type historyCache[T any] struct {
	mu    sync.Mutex
	cache map[string]*T
	fifo  []string
	next  int
}

// LoadBriefs retains the original full read for stores without window support.
func LoadBriefs[T any](ctx context.Context, store BriefStore, decode func(db.TaskBriefRow) *T) (map[string]*T, *BriefHistory[T], []db.TaskBriefTodoRow, error) {
	var rows []db.TaskBriefRow
	var links []db.TaskBriefTodoRow
	var err error
	var h *BriefHistory[T]
	if reader, ok := store.(briefReader); ok {
		h = &BriefHistory[T]{reader: reader, decode: decode}
		rows, h.headers, links, err = reader.TaskBriefWindow(ctx, time.Now().Add(-7*24*time.Hour))
	} else {
		rows, links, err = store.ListTaskBriefs(ctx)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	hot := make(map[string]*T, len(rows))
	for _, r := range rows {
		if v := decode(r); v != nil {
			hot[r.ID] = v
		}
	}
	return hot, h, links, nil
}

// Header returns the startup projection. A live book entry always takes precedence.
func (h *BriefHistory[T]) Header(id string) (db.TaskBriefHeader, bool) {
	if h == nil {
		return db.TaskBriefHeader{}, false
	}
	head, ok := h.headers[id]
	return head, ok
}

// ReadLocked temporarily releases the book lock during I/O. A write that
// promoted the brief in the meantime wins, even if the read failed.
func (h *BriefHistory[T]) ReadLocked(ctx context.Context, mu *sync.Mutex, hot map[string]*T, id string) (*T, error) {
	if v := hot[id]; v != nil {
		return v, nil
	}
	if _, ok := h.Header(id); !ok {
		return nil, nil
	}
	h.mu.Lock()
	cached := h.cache[id]
	h.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	mu.Unlock()
	got, err := h.read(ctx, []string{id})
	mu.Lock()
	if v := hot[id]; v != nil {
		return v, nil
	}
	if err == nil && got[id] == nil {
		return nil, fmt.Errorf("cannot load task brief %q", id)
	}
	return got[id], err
}

// ConversationTodos limits the brief lookup to owned tasks whose request could
// match. Other references (such as a log entry) still need an exact message check.
func ConversationTodos(todos []string, current, conversation string, links map[string]string, conversations map[string][]string) map[string]bool {
	selected := map[string]bool{}
	for _, todo := range todos {
		if todo != current && slices.Contains(conversations[links[todo]], conversation) {
			selected[todo] = true
		}
	}
	return selected
}

// Batch fetches only selected cold briefs, in one query for a full list. The
// result belongs to this read and does not grow the resident cache past its cap.
func (h *BriefHistory[T]) Batch(ctx context.Context, mu *sync.Mutex, hot map[string]*T, links map[string]string, selected map[string]bool) (map[string]*T, error) {
	if h == nil || len(h.headers) == 0 {
		return nil, nil
	}
	var ids []string
	seen := map[string]bool{}
	for todo, id := range links {
		if selected != nil {
			if _, ok := selected[todo]; !ok {
				continue
			}
		}
		if _, ok := h.headers[id]; ok && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	// A write can promote a startup header even after its FIFO entry expires.
	// Hold the book lock only for the live lookup, never for the database read.
	mu.Lock()
	ids = slices.DeleteFunc(ids, func(id string) bool { return hot[id] != nil })
	mu.Unlock()
	return h.read(ctx, ids)
}

func (h *BriefHistory[T]) read(ctx context.Context, ids []string) (map[string]*T, error) {
	return h.fetch(ctx, ids, func(ctx context.Context, missing []string, out map[string]*T) error {
		rows, err := h.reader.TaskBriefsByID(ctx, missing)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if v := h.decode(r); v != nil {
				out[r.ID] = v
			}
		}
		return nil
	})
}

func (h *historyCache[T]) fetch(ctx context.Context, ids []string, load func(context.Context, []string, map[string]*T) error) (map[string]*T, error) {
	out := make(map[string]*T, len(ids))
	h.mu.Lock()
	var missing []string
	for _, id := range ids {
		if v := h.cache[id]; v != nil {
			out[id] = v
		} else {
			missing = append(missing, id)
		}
	}
	h.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := load(ctx, missing, out); err != nil {
		return nil, err
	}
	// A scan larger than the entire FIFO would evict every entry on each pass.
	if len(ids) > historyLimit {
		return out, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cache == nil {
		h.cache = make(map[string]*T)
	}
	for _, id := range missing {
		if v := h.cache[id]; v != nil {
			out[id] = v
			continue
		}
		if out[id] == nil {
			continue // A missing or malformed row must not hide the rest of the list.
		}
		if len(h.fifo) < historyLimit {
			h.fifo = append(h.fifo, id)
		} else {
			delete(h.cache, h.fifo[h.next])
			h.fifo[h.next] = id
			h.next = (h.next + 1) % historyLimit
		}
		h.cache[id] = out[id]
	}
	return out, nil
}
