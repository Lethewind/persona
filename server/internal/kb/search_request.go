package kb

import (
	"context"
	"strings"
	"time"
)

// searchFileState is the verification one request keeps for a file. st is only retained after a successful stat, so
// a missing file is checked again if a later fallback round reaches it. path caches the combined scope/visibility and
// meeting-fold decision. There is deliberately no path-keyed map in the hot reuse path: every slice is aligned with
// the directory vector it belongs to and indexed by the file's ordinal.
type searchFileState struct {
	st   fileTime
	path uint8
}

const (
	searchPathUnknown uint8 = iota
	searchPathAllowed
	searchPathDenied
)

// searchRequest is the directory and verification snapshot shared by the fallback rounds of one top-level tiered
// search. It never escapes the request. A Store mutation or a different index snapshot invalidates the whole
// snapshot, so a later round cannot reuse a permission, meeting or index decision across a write or segment swap.
type searchRequest struct {
	engine     *Engine
	ctx        context.Context
	kindFilter string
	messages   bool
	skipPath   func(string) bool

	handoff   *searchHandoff
	directory *searchDirectory
	dirty     map[string]bool
	ready     bool
	mutation  uint64
	snap      *searchSnap
	gen       uint64

	order        searchOrder
	fileStates   []searchFileState
	dayRanks     map[string]time.Time
	folded       func(string) bool
	recording    *recordingSearchCache
	walkDuration time.Duration
	recDuration  time.Duration
	didWalk      bool
}

func newSearchRequest(ctx context.Context, e *Engine, kindFilter string, messages bool, skipPath func(string) bool) *searchRequest {
	if ctx == nil {
		ctx = context.Background()
	}
	return &searchRequest{engine: e, ctx: ctx, kindFilter: kindFilter, messages: messages, skipPath: skipPath}
}

// prepare returns the directory order for this round. The first round walks; later rounds reuse the compact vectors
// until a generation changes. filter.snap is the exact index segment identity the stats were checked against.
func (r *searchRequest) prepare(filter *searchFilter) {
	var snap *searchSnap
	if filter != nil {
		snap = filter.snap
	}
	mutation := uint64(0)
	if r.engine.Store != nil {
		mutation = r.engine.Store.MutationVersion()
	}
	if r.ready && r.directory == nil && mutation == r.mutation && snap == r.snap {
		r.didWalk = false
		r.walkDuration = 0
		r.recDuration = 0
		return
	}

	walkStart := time.Now()
	r.directory, r.dirty = nil, nil
	if !r.indexedOrder(filter) {
		r.order = r.engine.rankedFilesContext(r.ctx, r.kindFilter, r.messages)
	}
	r.walkDuration = time.Since(walkStart)
	r.didWalk = r.directory == nil

	r.fileStates = make([]searchFileState, len(r.order.files))
	if r.messages && (r.kindFilter == "" || r.kindFilter == KindChat) {
		r.dayRanks = make(map[string]time.Time)
		last := ""
		for _, d := range r.order.days {
			if d.name == last { // the days come sorted by date, one run of files for each
				continue
			}
			last = d.name
			if _, seen := r.dayRanks[d.name]; !seen {
				at, _ := time.ParseInLocation(time.DateOnly, strings.TrimSuffix(d.name, ".md"), r.engine.Store.Zone())
				r.dayRanks[d.name] = at
			}
		}
	} else {
		r.dayRanks = nil
	}

	// One lazy fold closure per snapshot: the first meeting candidate still builds the complete fold, but later
	// fallback rounds do not construct and read it again.
	r.folded = r.engine.foldedMeetingFiles(r.ctx)
	if r.kindFilter == "" || r.kindFilter == KindRecording {
		recStart := time.Now()
		r.recording = r.engine.Store.recordingSearchSourceContext(r.ctx)
		r.recording.shared = &r.engine.find
		r.recDuration = time.Since(recStart)
	} else {
		r.recording = nil
		r.recDuration = 0
	}
	r.gen = r.engine.find.begin()
	r.mutation = mutation
	r.snap = snap
	r.ready = true
}

// scopeAllowed evaluates the request's visibility predicate and meeting-fold rule. Callers must only ask after the
// index has ruled the file in, so an index-excluded hidden file never reaches the expensive read. A denial is cached
// for this generation; an allow with a non-nil skipPath is deliberately checked again on each fallback round, so a
// permission revoke cannot become stale authorization. Stat and directory reuse do not depend on this decision.
func (r *searchRequest) scopeAllowed(rel string, state *searchFileState, includeFold bool) bool {
	if state.path == searchPathDenied {
		return false
	}
	if r.skipPath != nil {
		if r.skipPath(rel) {
			state.path = searchPathDenied
			return false
		}
		if includeFold && r.folded != nil && r.folded(rel) {
			state.path = searchPathDenied
			return false
		}
		return true
	}
	if state.path == searchPathAllowed {
		return true
	}
	if includeFold && r.folded != nil && r.folded(rel) {
		state.path = searchPathDenied
		return false
	}
	state.path = searchPathAllowed
	return true
}
