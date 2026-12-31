package routes

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/telemetry"
)

const pageValidatorCacheLimit = 64

type pageValidatorEntry struct {
	query        string
	revision     string
	tag          string
	taskRevision string
}

// PageValidatorCache maps a canonical request key plus a lightweight revision key to the
// previously emitted weak ETag so conditional GET /api/v1/tasks requests can return
// 304 Not Modified before hydrating, projecting, filtering, or marshaling the list.
type PageValidatorCache struct {
	mu      sync.RWMutex
	entries []pageValidatorEntry // most recently used at the end
}

// TaskListQueryKey returns the canonical cache key for one GET /api/v1/tasks request shape.
func TaskListQueryKey(query url.Values, lang i18n.Lang, fullRole bool) string {
	return query.Encode() + "|" + string(lang) + "|" + strconv.FormatBool(fullRole)
}

// Match returns the cached weak ETag and task revision when revision matches the last recorded
// build for query and ifNoneMatch matches that ETag.
func (c *PageValidatorCache) Match(query, revision string, ifNoneMatch []string) (tag, taskRevision string, ok bool) {
	return c.MatchCtx(context.Background(), query, revision, ifNoneMatch)
}

// MatchCtx is Match with lock-wait tracing on ctx.
func (c *PageValidatorCache) MatchCtx(ctx context.Context, query, revision string, ifNoneMatch []string) (tag, taskRevision string, ok bool) {
	if c == nil || revision == "" || len(ifNoneMatch) == 0 {
		return "", "", false
	}
	endLock := telemetry.ListLock(ctx, telemetry.ListTasks, "validator_cache")
	c.mu.RLock()
	endLock()
	idx := -1
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].query == query && c.entries[i].revision == revision {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.RUnlock()
		return "", "", false
	}
	entry := c.entries[idx]
	// Keep hot entries in the MRU half on a pure read-lock path without exclusive lock contention.
	promote := len(c.entries) > 8 && idx < len(c.entries)/2
	c.mu.RUnlock()
	if !assistantwire.WeakETagMatches(ifNoneMatch, entry.tag) {
		return "", "", false
	}
	if promote {
		c.mu.Lock()
		for i := len(c.entries) - 1; i >= 0; i-- {
			if c.entries[i].query == query && c.entries[i].revision == revision {
				if i < len(c.entries)-1 {
					e := c.entries[i]
					c.entries = append(slices.Delete(c.entries, i, i+1), e)
				}
				break
			}
		}
		c.mu.Unlock()
	}
	return entry.tag, entry.taskRevision, true
}

// Record stores the ETag emitted for query at revision, replacing any older revision for the
// same query and evicting the least recently used entry past pageValidatorCacheLimit.
func (c *PageValidatorCache) Record(query, revision, tag, taskRevision string) {
	c.RecordCtx(context.Background(), query, revision, tag, taskRevision)
}

// RecordCtx is Record with lock-wait tracing on ctx.
func (c *PageValidatorCache) RecordCtx(ctx context.Context, query, revision, tag, taskRevision string) {
	if c == nil || revision == "" || tag == "" {
		return
	}
	entry := pageValidatorEntry{
		query:        query,
		revision:     revision,
		tag:          tag,
		taskRevision: taskRevision,
	}
	endLock := telemetry.ListLock(ctx, telemetry.ListTasks, "validator_cache")
	c.mu.Lock()
	endLock()
	defer c.mu.Unlock()
	if idx := slices.IndexFunc(c.entries, func(e pageValidatorEntry) bool { return e.query == query }); idx >= 0 {
		c.entries = append(slices.Delete(c.entries, idx, idx+1), entry)
		return
	}
	if len(c.entries) >= pageValidatorCacheLimit {
		c.entries = slices.Delete(c.entries, 0, 1)
	}
	c.entries = append(c.entries, entry)
}

// TaskValidatorKey builds the composite lightweight revision key for GET /api/v1/tasks.
func TaskValidatorKey(taskRev string, rows, categories, gen uint64, storeVer string) string {
	if taskRev == "" {
		return ""
	}
	return taskRev + "|" + strconv.FormatUint(rows, 10) + "|" + strconv.FormatUint(categories, 10) +
		"|" + strconv.FormatUint(gen, 10) + "|" + storeVer
}

// TaskValidatorRevision returns the combined lightweight revision key, task revision, and committed
// store version for an unscoped request.
func TaskValidatorRevision(ctx context.Context, source todolist.Source, taskRevFn func() string) (revKey, taskRev, storeVer string) {
	return TaskValidatorRevisionCtx(ctx, source, func(context.Context) string { return taskRevFn() })
}

// TaskValidatorRevisionCtx is TaskValidatorRevision with revision phase tracing propagated into taskRevFn.
func TaskValidatorRevisionCtx(ctx context.Context, source todolist.Source, taskRevFn func(context.Context) string) (revKey, taskRev, storeVer string) {
	revCtx, endRev := telemetry.ListPhase(ctx, telemetry.ListTasks, telemetry.PhaseRevision)
	defer endRev(-1)
	sourceKey, ver, ok, err := source.ValidatorSnapshot(revCtx)
	if err != nil || !ok {
		return "", "", ""
	}
	taskRev = taskRevFn(revCtx)
	if taskRev == "" {
		return "", "", ver
	}
	return taskRev + "|" + sourceKey, taskRev, ver
}

// TryEarlyNotModified checks whether an eligible non-cursor conditional GET matches a previously
// recorded weak ETag at the current lightweight revision key, writing 304 without hydrating the list.
func (c *PageValidatorCache) TryEarlyNotModified(
	w http.ResponseWriter,
	r *http.Request,
	page assistantwire.TaskPage,
	eligible bool,
	lang i18n.Lang,
	fullRole bool,
	currentRevision func() (revKey, taskRev, storeVer string),
) (queryKey, storeVer string, served bool) {
	if !eligible {
		return "", "", false
	}
	queryKey = TaskListQueryKey(r.URL.Query(), lang, fullRole)
	revKey, _, storeVer := currentRevision()
	inm := r.Header.Values("If-None-Match")
	if len(inm) == 0 || revKey == "" {
		return queryKey, storeVer, false
	}
	tag, taskRev, ok := c.MatchCtx(r.Context(), queryKey, revKey, inm)
	if !ok {
		return queryKey, storeVer, false
	}
	telemetry.ListLookup(r.Context(), telemetry.ListTasks)(telemetry.LookupHit)
	ServeNotModified(w, page, tag, taskRev)
	return queryKey, storeVer, true
}

// ServeListPageAndRecord serves a built list snapshot and records its ETag in cache when eligible
// and the lightweight revision remained stable across the build.
func (c *PageValidatorCache) ServeListPageAndRecord(
	w http.ResponseWriter,
	r *http.Request,
	page assistantwire.TaskPage,
	snapshot ListSnapshot,
	pinnedToken string,
	pin func(ListSnapshot) string,
	eligible bool,
	queryKey, beforeStoreVer string,
	currentRevision func() (revKey, taskRev, storeVer string),
) {
	_, endEncode := telemetry.ListPhase(r.Context(), telemetry.ListTasks, telemetry.PhaseEncode)
	tag := ServeListPageTagged(w, r, page, snapshot, pinnedToken, pin)
	endEncode(len(snapshot.rows))
	if !eligible || tag == "" || snapshot.Revision() == "" || currentRevision == nil {
		return
	}
	if afterRevKey, afterTaskRev, afterStoreVer := currentRevision(); afterRevKey != "" &&
		afterTaskRev == snapshot.Revision() && (beforeStoreVer == "" || afterStoreVer == beforeStoreVer) {
		c.RecordCtx(r.Context(), queryKey, afterRevKey, tag, snapshot.Revision())
	}
}

// TraceBuild runs build inside a telemetry.PhaseBuild span for telemetry.ListTasks.
func TraceBuild(ctx context.Context, build func(context.Context) (ListSnapshot, error)) (ListSnapshot, error) {
	bctx, endBuild := telemetry.ListPhase(ctx, telemetry.ListTasks, telemetry.PhaseBuild)
	snap, err := build(bctx)
	endBuild(len(snap.rows))
	return snap, err
}

// ServeTaskList runs early-304 validation, snapshot read/build, refusal handling, and ETag-recorded
// page encoding for GET /api/v1/tasks in one traced flow.
func (c *PageValidatorCache) ServeTaskList(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	page assistantwire.TaskPage,
	full bool,
	lang i18n.Lang,
	cache *todolist.Projection[ListSnapshot],
	source todolist.Source,
	taskRevFn func(context.Context) string,
	build func(context.Context) (ListSnapshot, error),
	refuse func(error) bool,
) {
	eligible := full && !page.HasCursor()
	revFn := func() (string, string, string) { return TaskValidatorRevisionCtx(ctx, source, taskRevFn) }
	queryKey, beforeStoreVer, early304 := c.TryEarlyNotModified(w, r, page, eligible, lang, full, revFn)
	if early304 {
		return
	}
	snapshot, pinnedToken, pin, err := ReadListSnapshot(ctx, page, full, cache, source, build)
	if refuse(err) {
		return
	}
	c.ServeListPageAndRecord(w, r, page, snapshot, pinnedToken, pin, eligible, queryKey, beforeStoreVer, revFn)
}

// ServeNotModified writes a 304 Not Modified response with the same headers as ServeListPageWithPin.
func ServeNotModified(w http.ResponseWriter, page assistantwire.TaskPage, tag, taskRevision string) {
	h := w.Header()
	if page.OwnerRows() {
		h.Set(assistantwire.TaskOwnerRowsHeader, "1")
	}
	h.Set(assistantwire.TaskCloseGuardHeader, "1")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json")
	h.Set("ETag", tag)
	if taskRevision != "" {
		h.Set(assistantwire.TaskRevisionHeader, taskRevision)
	}
	w.WriteHeader(http.StatusNotModified)
}
