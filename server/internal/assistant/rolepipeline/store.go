package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// PipelineStore is the durable row surface the manager uses for collaboration pipelines.
type PipelineStore interface {
	TodoRolePipeline(ctx context.Context, todoID string) (*db.TodoRolePipelineRow, error)
	PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*db.TodoRolePipelineRow, error)
	DeleteTodoRolePipeline(ctx context.Context, todoID string) error
}

// PipelineBatchStore reads several rows in one query.
type PipelineBatchStore interface {
	TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*db.TodoRolePipelineRow, error)
}

// PipelineStoreHost exposes the manager's cache, store and notifications to the persistence functions.
type PipelineStoreHost interface {
	On(ctx context.Context) bool
	Store() PipelineStore
	Cached(todoID string) *assistantwire.RolePipeline
	SetCached(todoID string, p *assistantwire.RolePipeline)
	DropCached(todoID string)
	SaveCached(ctx context.Context, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error)
	ScheduleTimeout(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	Changed(ctx context.Context)
	Logf(format string, args ...any)
}

// LoadMissing reads and caches the persisted rows for ids, at most one batch query.
func LoadMissing(ctx context.Context, h PipelineStoreHost, ids []string) map[string]*assistantwire.RolePipeline {
	loaded := map[string]*assistantwire.RolePipeline{}
	if !h.On(ctx) || len(ids) == 0 {
		return loaded
	}
	st := h.Store()
	if st == nil {
		return loaded
	}
	var rows []*db.TodoRolePipelineRow
	if batch, ok := st.(PipelineBatchStore); ok {
		var err error
		if rows, err = batch.TodoRolePipelines(ctx, ids); err != nil {
			h.Logf("collaboration pipelines: read the list projection: %v", err)
			return loaded
		}
	} else {
		for _, id := range ids {
			if row, err := st.TodoRolePipeline(ctx, id); err == nil {
				rows = append(rows, row)
			}
		}
	}
	for _, row := range rows {
		if row == nil || row.TodoID == "" {
			continue
		}
		var p assistantwire.RolePipeline
		if json.Unmarshal(row.Pipeline, &p) != nil {
			continue
		}
		p.Revision = row.Revision
		loaded[row.TodoID] = cacheLoaded(ctx, h, row.TodoID, &p)
	}
	return loaded
}

// Load reads the cached document, or the store row once; a missing document is (nil, nil).
func Load(ctx context.Context, h PipelineStoreHost, todoID string) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	if p := h.Cached(todoID); p != nil {
		return p, nil
	}
	st := h.Store()
	if st == nil {
		return nil, nil
	}
	row, err := st.TodoRolePipeline(ctx, todoID)
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &p); err != nil {
		return nil, err
	}
	p.Revision = row.Revision
	return cacheLoaded(ctx, h, todoID, &p), nil
}

// A concurrent writer may have published a newer row, and scheduling can settle overdue seats synchronously.
func cacheLoaded(ctx context.Context, h PipelineStoreHost, todoID string, p *assistantwire.RolePipeline) *assistantwire.RolePipeline {
	h.SetCached(todoID, p)
	current := h.Cached(todoID)
	if current != nil && ParallelStageActive(current, current.Current) {
		h.ScheduleTimeout(ctx, todoID, current)
		return h.Cached(todoID)
	}
	return current
}

// LoadReadOnly reads the pipeline snapshot without writing the cache, scheduling a seat timer or settling overdue
// seats. Preflight validation and pure plans use it so a refused review has no side effects.
func LoadReadOnly(ctx context.Context, h PipelineStoreHost, todoID string) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	if p := h.Cached(todoID); p != nil {
		return p, nil
	}
	st := h.Store()
	if st == nil {
		return nil, nil
	}
	row, err := st.TodoRolePipeline(ctx, todoID)
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &p); err != nil {
		return nil, err
	}
	p.Revision = row.Revision
	return &p, nil
}

// Save writes with compare-and-set on expected revision and returns the new revision.
func Save(ctx context.Context, h PipelineStoreHost, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	p.UpdatedAt = now
	if st := h.Store(); st != nil {
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		row, err := st.PutTodoRolePipeline(ctx, string(p.TodoID), data, expected, now)
		if errors.Is(err, db.ErrTodoRolePipelineConflict) {
			// The cached copy is behind the stored document; the caller retries from a fresh read.
			h.DropCached(string(p.TodoID))
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
		p.Revision = row.Revision
	} else {
		saved, err := h.SaveCached(ctx, p, expected)
		if err != nil {
			return nil, err
		}
		h.Changed(ctx)
		return saved, nil
	}
	h.SetCached(string(p.TodoID), p)
	h.Changed(ctx)
	return Clone(p), nil
}

// Delete removes a to-do's pipeline row and cached copy.
func Delete(ctx context.Context, h PipelineStoreHost, todoID string) {
	if st := h.Store(); st != nil {
		if err := st.DeleteTodoRolePipeline(ctx, todoID); err != nil {
			h.Logf("task %s: deleting its collaboration pipeline: %v", todoID, err)
		}
	}
	h.DropCached(todoID)
}

// CleanupCached implements the in-memory compare-and-set branch for a manager without a durable store.
func CleanupCached(cur *assistantwire.RolePipeline, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	if expected == 0 && cur != nil || expected != 0 && (cur == nil || cur.Revision != expected) {
		return nil, ErrConflict
	}
	p.Revision = expected + 1
	return Clone(p), nil
}
