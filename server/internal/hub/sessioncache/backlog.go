package sessioncache

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// BacklogInitialTurns is the number of latest exchanges sent on initial WS subscribe backlog.
	BacklogInitialTurns = 2
	// BacklogMaxPages caps WS catch-up at 4,000 items (8 × 500) before signaling more_after.
	BacklogMaxPages = 8
)

// BacklogTip carries the hub's known transcript watermark and session state for
// reconciliation metadata on degraded or failed backlog frames.
type BacklogTip struct {
	seq           int
	history       string
	sessionStatus string
	sessionState  string
	sessionRev    int64
}

// Seq returns the hub's highest observed sequence for the conversation.
func (t BacklogTip) Seq() int { return t.seq }

// BuildBacklogTip combines a machine's last observed stream cursor with the hot
// tail cache tip and listed session metadata.
func BuildBacklogTip(c *Cache, key Key, lastSeq int, lastHistory, status, state string, rev int64) BacklogTip {
	seq, hist := lastSeq, lastHistory
	if cSeq, cHist, ok := c.Tip(key); ok && cSeq > seq {
		seq, hist = cSeq, cHist
	}
	return BacklogTip{
		seq:           seq,
		history:       hist,
		sessionStatus: status,
		sessionState:  state,
		sessionRev:    rev,
	}
}

// DefaultBacklogRetryDelays bounds transient retries for a single WebSocket backlog page.
var DefaultBacklogRetryDelays = []time.Duration{
	150 * time.Millisecond,
	350 * time.Millisecond,
}

// DefaultBacklogAttemptTimeout bounds a single session.items RPC attempt within
// the overall WebSocket backlog budget so one stalled call cannot monopolize
// the entire backlog window or multiply full timeouts across retries.
const DefaultBacklogAttemptTimeout = 10 * time.Second

// BacklogRetryPolicy bounds transient retries for a single WebSocket backlog page.
type BacklogRetryPolicy struct {
	delays         []time.Duration
	attemptTimeout time.Duration
	wait           func(context.Context, time.Duration) error
	retryable      func(error) bool
}

// NewBacklogRetryPolicy builds a retry policy for WebSocket backlog reconciliation.
func NewBacklogRetryPolicy(delays []time.Duration, attemptTimeout time.Duration, retryable func(error) bool) BacklogRetryPolicy {
	return BacklogRetryPolicy{delays: delays, attemptTimeout: attemptTimeout, retryable: retryable}
}

// DefaultBacklogRetryPolicy retries transient node errors twice with short bounded backoff.
var DefaultBacklogRetryPolicy = BacklogRetryPolicy{
	delays:         DefaultBacklogRetryDelays,
	attemptTimeout: DefaultBacklogAttemptTimeout,
}

// BacklogCallbacks hooks one RunBacklog loop into the hub's RPC, frame delivery,
// and error emission paths.
type BacklogCallbacks struct {
	fetch   func(ctx context.Context, params map[string]any, out *Page) error
	deliver func(page Page, moreAfter, batchMore bool) (keepGoing bool)
	onError func(after int, err error)
}

// NewBacklogCallbacks builds callbacks for RunBacklog.
func NewBacklogCallbacks(
	fetch func(ctx context.Context, params map[string]any, out *Page) error,
	deliver func(page Page, moreAfter, batchMore bool) (keepGoing bool),
	onError func(after int, err error),
) BacklogCallbacks {
	return BacklogCallbacks{fetch: fetch, deliver: deliver, onError: onError}
}

// BacklogQuery constructs the cache Query matching one WebSocket backlog page.
func BacklogQuery(since, after int, lazy, fold bool) Query {
	if since > 0 {
		return Query{after: true, afterSeq: after, lazyImages: lazy}
	}
	return Query{turns: BacklogInitialTurns, foldWork: fold, lazyImages: lazy}
}

// BacklogParams builds the session.items RPC parameter map for one WebSocket backlog page.
func BacklogParams(sid string, since, after int, lazy, fold bool) map[string]any {
	params := map[string]any{"session_id": sid, "lazy_images": lazy}
	if since > 0 {
		params["after_seq"] = after
	} else {
		params["turns"] = BacklogInitialTurns
		if fold {
			params["fold_work"] = true
		}
	}
	return params
}

// BacklogNext computes whether a catch-up backlog loop should request another page,
// the next after_seq cursor, and whether catch-up stopped with more_after remaining.
// after is the current catch-up cursor (the initial since on page 0).
func BacklogNext(after, page, maxPages int, p Page) (nextAfter int, more bool, cappedMoreAfter bool) {
	if after <= 0 || !p.MoreAfter() {
		return 0, false, false
	}
	if items := p.Items(); len(items) > 0 {
		nextAfter = items[len(items)-1].Seq
	}
	if to := p.ToSeq(); to != nil && *to > nextAfter {
		nextAfter = *to
	}
	if nextAfter <= after || page+1 >= maxPages {
		return 0, false, true
	}
	return nextAfter, true, false
}

// BacklogFrameState computes the continuation cursor and frame flags for one
// delivered backlog page. Stale fallback pages never loop for another remote
// page and set more_after=true whenever the stale tail is incomplete or behind
// the hub's known tip sequence.
func BacklogFrameState(after, page, maxPages int, p Page, tipSeq int) (nextAfter int, more, moreAfter, batchMore bool) {
	if p.Stale() {
		to := intOf(p.ToSeq())
		return 0, false, p.MoreAfter() || (tipSeq > 0 && to < tipSeq), false
	}
	if after <= 0 {
		return 0, false, p.MoreAfter(), false
	}
	nextAfter, more, capped := BacklogNext(after, page, maxPages, p)
	if capped {
		return 0, false, true, false
	}
	return nextAfter, more, false, more
}

// BacklogErrorFrame builds the WebSocket error frame emitted when backlog
// reconciliation cannot complete, attaching structured incomplete/retryable and
// hub-known tip metadata while preserving the localized error payload.
func BacklogErrorFrame(raw []byte, machineID, sid string, since, after int, err error, tip BacklogTip) map[string]any {
	failure := map[string]any{}
	_ = json.Unmarshal(raw, &failure)
	if failure == nil {
		failure = map[string]any{}
	}
	failure["type"] = "error"
	failure["machine_id"] = machineID
	failure["session_id"] = sid
	failure["backlog"] = true
	failure["incomplete"] = true
	failure["retryable"] = NodeUnavailable(err)
	failure["since_seq"] = since
	failure["after_seq"] = after
	if tip.seq > 0 {
		failure["latest_seq"] = tip.seq
	}
	if tip.history != "" {
		failure["history"] = tip.history
	}
	if tip.sessionStatus != "" {
		failure["session_status"] = tip.sessionStatus
	}
	if tip.sessionState != "" {
		failure["session_state"] = tip.sessionState
	}
	if tip.sessionRev > 0 {
		failure["session_rev"] = tip.sessionRev
	}
	return failure
}

// BacklogFetch executes one WebSocket backlog session.items read. When the
// session is listed with a positive revision and the hot tail cache already
// holds a fresh contiguous answer, it serves immediately without contacting
// the node. Otherwise it fences both initial (since == 0) and incremental
// (since > 0) reads with BeginRead, warms the cache with StoreRead on success,
// and falls back to StaleRead on NodeUnavailable failures so clients receive a
// fenced stale snapshot instead of an error frame.
func (c *Cache) BacklogFetch(
	key Key,
	session Session,
	sid string,
	since, after, page int,
	lazy, fold bool,
	fetch func(params map[string]any, out *Page) error,
) (Page, error) {
	return c.BacklogReconcile(
		context.Background(), key, session, sid, since, after, page,
		lazy, fold, false, BacklogRetryPolicy{},
		func(_ context.Context, params map[string]any, out *Page) error { return fetch(params, out) },
	)
}

// BacklogReconcile fetches one WebSocket backlog page with offline stale fast
// path, fresh hot-cache lookup, bounded transient retry on recoverable node
// failures, fenced StoreRead cache warming, and fenced StaleRead fallback for
// both initial (since == 0) and incremental (since > 0) catch-ups.
func (c *Cache) BacklogReconcile(
	ctx context.Context,
	key Key,
	session Session,
	sid string,
	since, after, page int,
	lazy, fold, offline bool,
	policy BacklogRetryPolicy,
	fetch func(ctx context.Context, params map[string]any, out *Page) error,
) (Page, error) {
	q := BacklogQuery(since, after, lazy, fold)
	if c != nil && offline {
		if p, ok := c.Stale(key, session, q); ok {
			return p, nil
		}
	}
	if c != nil && session.listed && session.rev > 0 {
		if p, ok := c.Lookup(key, session, q); ok {
			return p, nil
		}
	}
	params := BacklogParams(sid, since, after, lazy, fold)
	ticket := c.BeginRead(key)
	wait := policy.wait
	if wait == nil {
		wait = waitContext
	}
	retryable := policy.retryable
	if retryable == nil {
		retryable = NodeUnavailable
	}
	var res Page
	var err error
	for attempt := 0; ; attempt++ {
		res = Page{}
		callCtx := ctx
		var cancelAttempt context.CancelFunc
		if policy.attemptTimeout > 0 {
			callCtx, cancelAttempt = context.WithTimeout(ctx, policy.attemptTimeout)
		}
		err = fetch(callCtx, params, &res)
		if cancelAttempt != nil {
			cancelAttempt()
		}
		if err == nil {
			c.StoreRead(key, ticket, session, q, res)
			return res, nil
		}
		if ctx.Err() != nil || attempt >= len(policy.delays) || !NodeUnavailable(err) || !retryable(err) {
			break
		}
		if waitErr := wait(ctx, policy.delays[attempt]); waitErr != nil {
			err = waitErr
			break
		}
		if c != nil && session.listed && session.rev > 0 {
			if p, ok := c.Lookup(key, session, q); ok {
				return p, nil
			}
		}
	}
	if NodeUnavailable(err) {
		if p, ok := c.StaleRead(key, session, q, ticket); ok {
			return p, nil
		}
	}
	return Page{}, err
}

// RunBacklog drives a complete WebSocket backlog reconciliation loop across
// pages up to BacklogMaxPages, delivering each page via cb.Deliver and emitting
// structured failure state via cb.OnError if reconciliation cannot complete.
func (c *Cache) RunBacklog(
	ctx context.Context,
	key Key,
	session Session,
	sid string,
	since int,
	lazy, fold, offline bool,
	tipSeq int,
	policy BacklogRetryPolicy,
	cb BacklogCallbacks,
) {
	after := since
	for page := 0; ctx.Err() == nil; page++ {
		res, err := c.BacklogReconcile(ctx, key, session, sid, since, after, page, lazy, fold, offline, policy, cb.fetch)
		if ctx.Err() == context.Canceled {
			return
		}
		if err != nil {
			if cb.onError != nil {
				cb.onError(after, err)
			}
			return
		}
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(after, page, BacklogMaxPages, res, tipSeq)
		if cb.deliver != nil && !cb.deliver(res, moreAfter, batchMore) {
			return
		}
		if !more {
			return
		}
		after = nextAfter
	}
}

// ItemsFrameParams holds the fields serialized into an outbound WebSocket
// type="items" frame.
type ItemsFrameParams struct {
	machineID        string
	sessionID        string
	items            []proto.Item
	span             Span
	committedToSeq   *int
	backlog          bool
	partial          bool
	fallback         bool
	stale            bool
	hasMore          *bool
	moreAfter        bool
	includeHasMore   bool
	includeMoreAfter bool
	includeBatchMore bool
}

// NewItemsFrameParams constructs parameters for BuildItemsFrameMap.
func NewItemsFrameParams(
	machineID, sessionID string,
	items []proto.Item,
	span Span,
	committedToSeq *int,
	backlog, partial, fallback, stale bool,
	hasMore *bool,
	moreAfter, includeHasMore, includeMoreAfter, includeBatchMore bool,
) ItemsFrameParams {
	return ItemsFrameParams{
		machineID: machineID, sessionID: sessionID, items: items, span: span,
		committedToSeq: committedToSeq, backlog: backlog, partial: partial,
		fallback: fallback, stale: stale, hasMore: hasMore, moreAfter: moreAfter,
		includeHasMore: includeHasMore, includeMoreAfter: includeMoreAfter,
		includeBatchMore: includeBatchMore,
	}
}

// BuildItemsFrameMap builds the wire JSON map for one WebSocket type="items" frame.
func BuildItemsFrameMap(p ItemsFrameParams) map[string]any {
	items := p.items
	if items == nil {
		items = []proto.Item{}
	}
	out := map[string]any{
		"type": "items", "machine_id": p.machineID, "session_id": p.sessionID, "items": items,
	}
	if p.span.history != "" {
		out["history"] = p.span.history
	}
	if p.span.fromSeq != nil {
		out["from_seq"] = *p.span.fromSeq
	}
	if p.span.toSeq != nil {
		out["to_seq"] = *p.span.toSeq
	}
	if p.span.clearFloorSeq != nil {
		out["clear_floor_seq"] = *p.span.clearFloorSeq
	}
	if p.committedToSeq != nil {
		out["committed_to_seq"] = *p.committedToSeq
	}
	if p.backlog {
		out["backlog"] = true
	}
	if p.partial {
		out["partial"] = true
	}
	if p.fallback {
		out["fallback"] = true
	}
	if p.stale {
		out["stale"] = true
	}
	if p.includeHasMore && p.hasMore != nil {
		out["has_more"] = *p.hasMore
	}
	if p.includeMoreAfter && p.moreAfter {
		out["more_after"] = true
	}
	if p.includeBatchMore {
		out["batch_more"] = true
	}
	return out
}

// History returns the span's transcript generation token.
func (s Span) History() string { return s.history }

// FromSeq returns the span's exclusive lower sequence bound, when present.
func (s Span) FromSeq() *int { return s.fromSeq }

// ToSeq returns the span's inclusive upper sequence bound, when present.
func (s Span) ToSeq() *int { return s.toSeq }

// ClearFloorSeq returns the span's exclusive clear-floor bound, when present.
func (s Span) ClearFloorSeq() *int { return s.clearFloorSeq }

// SplitChunkSpan computes the contiguous span of one chunk split from orig.
func SplitChunkSpan(orig Span, chunk []proto.Item, first, last bool, prevTo int) Span {
	sp := Span{history: orig.history, clearFloorSeq: orig.clearFloorSeq}
	if first {
		sp.fromSeq = orig.fromSeq
	} else if orig.toSeq != nil {
		from := prevTo
		sp.fromSeq = &from
	}
	if orig.toSeq == nil {
		return sp
	}
	if last {
		sp.toSeq = orig.toSeq
		return sp
	}
	chunkTo := prevTo
	if first && orig.fromSeq != nil && *orig.fromSeq > chunkTo {
		chunkTo = *orig.fromSeq
	}
	for _, it := range chunk {
		if it.Seq > chunkTo {
			chunkTo = it.Seq
		}
	}
	if chunkTo > *orig.toSeq {
		chunkTo = *orig.toSeq
	}
	sp.toSeq = &chunkTo
	return sp
}

// CanDowngradeRewriteBroadcast reports whether an oversized from_seq=0 rewrite
// broadcast can be downgraded to a lightweight history-reset frame.
func CanDowngradeRewriteBroadcast(backlog bool, span Span, items []proto.Item) (int, bool) {
	if backlog || span.history == "" || span.fromSeq == nil || *span.fromSeq != 0 || len(items) == 0 {
		return 0, false
	}
	resetSeq := 0
	if span.toSeq != nil && *span.toSeq > resetSeq {
		resetSeq = *span.toSeq
	}
	for _, it := range items {
		if it.Seq > resetSeq {
			resetSeq = it.Seq
		}
	}
	if resetSeq <= 0 {
		return 0, false
	}
	return resetSeq, true
}
