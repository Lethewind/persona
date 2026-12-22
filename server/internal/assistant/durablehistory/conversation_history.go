package durablehistory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/timelinewire"
	"github.com/nwverse/persona/server/internal/transcript"
	"golang.org/x/sync/singleflight"
)

const (
	// SettingKey is the setting that turns durable history on and off (on when it is unset).
	SettingKey = "assistant.history"
	// ProbeInterval is how long a listed conversation's stored history goes without its source being asked again.
	ProbeInterval               = 30 * time.Second
	historyOfflineProbeInterval = 10 * time.Minute
	historyPersistTimeout       = 15 * time.Second
	historyUpgradeTimeout       = 10 * time.Second
	// historyStoreWait is how long a source read waits for its page to be stored before it answers anyway. A store is
	// usually a few milliseconds and the reader then finds the page in the database as before; a slow one (full-text
	// upgrades read one by one from a busy node) finishes behind the answer.
	historyStoreWait = 300 * time.Millisecond
	// historyDurableReadTimeout bounds one durable read made while a reader waits (a page, a user-input index, a
	// handoff). The database answers these in milliseconds; when it does not (a bad plan, a stalled disk) the reader
	// goes on to the source, which has the same lines, instead of spending the hub's whole 29.5 s deadline there and
	// then reaching the node with no time left (#19453).
	historyDurableReadTimeout = 5 * time.Second
)

// ErrGenerationUnavailable is a source page without a history generation: nothing of it can be stored.
var ErrGenerationUnavailable = errors.New("runtime did not provide a history generation")

// PageStore is what durable history reads and writes of the manager's database; a store without it keeps none.
type PageStore interface {
	ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
	PutConversationPage(context.Context, db.ConversationPage) error
	ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error)
	ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error)
	PutConversationSummary(context.Context, string, string, string, int64, string) error
	ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error)
}

type conversationHistoryBook struct {
	mu               sync.Mutex
	now              func() time.Time
	wake             chan struct{}
	changes, checked map[searchKey]uint64
	probed           map[searchKey]time.Time
	retry            map[searchKey]historyRetry
	// settled is, by conversation, the revision at which historySync last found the stored history complete and the
	// change count then: while both are the same and no probe is due, a sweep does not read the database again for it
	// (#21969: four round trips a conversation a second, when nothing had changed).
	settled map[searchKey]historySettled
	// looks is, by listed conversation (the machine the sweep found it on), what the sweep's last authoritative look
	// found: while it still holds, the sweep reads nothing for the conversation, not even the logical lookup (#22290).
	looks map[searchKey]historyLook
	// quiet is what the sweep knows of the conversations a machine lists no more (quiet.go, #28304).
	quiet quietBook
	// reads shares identical source pages, pressure holds background stores while durable reads time out, and
	// persisting deduplicates per-conversation page stores and bounds concurrency across reads and sweeps (histguard).
	// archiveSync coalesces repairs of the same unlisted physical transcript.
	reads       histguard.Reads[Page]
	pressure    histguard.Pressure
	archiveSync singleflight.Group
	deltaSync   singleflight.Group
	persisting  histguard.PersistGate[searchKey]
	// deltaPending and deltaWorker coalesce active-conversation rev/activity hints into one bounded incremental
	// catch-up worker (delta_sync.go).
	deltaPending map[searchKey]struct{}
	deltaWorker  bool
	// navPending and navWorker lazily backfill the lightweight navigation projection for older durable histories.
	navPending map[searchKey]struct{}
	navWorker  bool
	// remembered, when set (tests), is told each time a background store ends.
	remembered func(searchKey, error)
	// durableRead, when set (tests), replaces historyDurableReadTimeout.
	durableRead time.Duration
}

// DurableRead bounds a durable read made on a waiting reader's behalf (historyDurableReadTimeout). A read
// that runs out of it fails like any database error, and every caller then reads the source with the time left.
func (c *Component) DurableRead(ctx context.Context) (context.Context, context.CancelFunc) {
	c.history.mu.Lock()
	limit := c.history.durableRead
	c.history.mu.Unlock()
	if limit <= 0 {
		limit = historyDurableReadTimeout
	}
	return context.WithTimeout(ctx, limit)
}

// historyDurableReadFailed logs a durable read that ran out of its own bound while the reader still had time: the
// database, not the reader, was slow, and the answer comes from the source instead.
func (c *Component) historyDurableReadFailed(ctx, read context.Context, h *db.ConversationHistory, what string, err error) {
	if ctx.Err() == nil && read.Err() != nil {
		c.host.Logf("assistant: durable history %s for %s/%s took over its bound: %v; reading the source", what, h.MachineID, h.SessionID, err)
		if hold := c.history.pressure.Failed(c.historyNow()); hold > 0 {
			c.host.Logf("assistant: durable history reads keep timing out; background history stores wait %s", hold)
		}
	}
}

func (c *Component) historyNow() time.Time {
	c.history.mu.Lock()
	nowFn := c.history.now
	c.history.mu.Unlock()
	if nowFn != nil {
		return nowFn()
	}
	return time.Now()
}

type historyRetry struct {
	until    time.Time
	revision int64
	change   uint64
}

// historySettled is a conversation whose stored history was found complete at revision, with change events told of it.
type historySettled struct {
	revision int64
	change   uint64
}

// historyLook is what historySweep's last authoritative look at a listed conversation found, with the machine's
// physical aliases it read under: the machine its durable history is kept under (source), or that it is deleted.
// A source look holds while historySync would read nothing for that key (historyState's idle); a deleted look while
// revision and change are the conversation's and until has not passed. Either way, anything that would make the
// sweep read or write goes back to the authoritative lookup first.
type historyLook struct {
	aliases  string
	source   string
	deleted  bool
	revision int64
	change   uint64
	until    time.Time
}

// DB is the database durable history reads and writes for ctx: nil without a database, and while the owner has
// turned durable history off, except for a logical conversation's physical source (histguard.LogicalSourceKey).
func (c *Component) DB(ctx context.Context) PageStore {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	if ctx.Value(histguard.LogicalSourceKey{}) != nil {
		durable, _ := st.(PageStore)
		return durable
	}
	var setting struct {
		Enabled *bool `json:"enabled"`
	}
	_, err := st.Setting(ctx, SettingKey, &setting)
	if err != nil || (setting.Enabled != nil && !*setting.Enabled) {
		return nil
	}
	durable, _ := st.(PageStore)
	return durable
}

// Source calls machine's node for durable history: the call is marked as the source's own (histguard.SourceKey), so
// it never reads itself back from the database.
func (c *Component) Source(ctx context.Context, machine, method string, params, out any) error {
	return c.host.Call(context.WithValue(ctx, histguard.SourceKey{}, true), machine, method, params, out)
}

// Desktop, Remote, and CLI Antigravity companions number transcript records from one.
func agyHistorySession(sid string) bool {
	return histguard.IsAgyHistorySession(sid)
}

// Generation reads the current source token without ingesting a page.
func (c *Component) Generation(ctx context.Context, machine, sid string, through int) (string, error) {
	var result struct {
		History string `json:"history"`
	}
	if agyHistorySession(sid) {
		// AGY item sequences start at one. Older nodes and companions already
		// return the current generation on this empty, exclusive older page.
		// An after_seq page can carry hundreds of items regardless of limit.
		err := c.Source(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "before_seq": 1, "limit": 1, "lazy_images": true}, &result)
		if err == nil && result.History != "" {
			return result.History, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result.History = ""
	}
	// Keep the existing probe for other runtimes and for an older peer
	// that did not return a generation on the empty older page.
	err := c.Source(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "after_seq": through, "limit": 1, "lazy_images": true}, &result)
	return result.History, err
}

func (c *Component) historyAfter(ctx context.Context, machine, sid string, after int) (Page, error) {
	read, cancel := context.WithTimeout(ctx, historyPersistTimeout)
	defer cancel()
	var page Page
	err := c.Source(read, machine, assistantwire.DeviceSessionItems, map[string]any{
		"session_id": sid, "after_seq": after, "limit": 500, "lazy_images": true,
	}, &page)
	return page, err
}

// Params are a session.items (and session.item, session.image, assistant.handoff) call's parameters as durable history
// reads them.
type Params struct {
	SessionID          string `json:"session_id"`
	ItemID             string `json:"item_id"`
	Preview            int    `json:"preview"`
	IncludeBeforeClear bool   `json:"include_before_clear"`
	Before             *int   `json:"before_seq"`
	After              *int   `json:"after_seq"`
	From               *int   `json:"from_seq"`
	Through            *int   `json:"through_seq"`
	Limit              int    `json:"limit"`
	Turns              int    `json:"turns"`
	LazyImages         bool   `json:"lazy_images"`
	SkipBackground     bool   `json:"skip_background"` // assistant.handoff: leave the background rounds out of the recent messages (prompts.BackgroundRounds)
	FoldWork           bool   `json:"fold_work"`
	FoldBackground     bool   `json:"fold_background"`
	// TimelineMeta opts this answer into source-authoritative display metadata. FoldClasses is an optional
	// comma-separated selection; when present, only those independently movable rounds are compressed.
	TimelineMeta bool   `json:"timeline_meta,omitempty"`
	FoldClasses  string `json:"fold_classes,omitempty"`
	// TurnRawLimit is an internal wider raw-item scan budget forwarded by the logical layer when it combines
	// segments and folds background rounds itself. It is never an HTTP query parameter.
	TurnRawLimit      int      `json:"turn_raw_limit,omitempty"`
	Strict            bool     `json:"strict_read"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids,omitempty"`
	// ActivePlanIDs are task_plan receipt ids whose plan is still open and awaiting the owner's Start. The manager
	// injects them from its live plan state; a client-supplied set can only make folding more conservative.
	ActivePlanIDs  []string `json:"active_plan_ids,omitempty"`
	StarredItemIDs []string `json:"starred_item_ids,omitempty"`
}

// Page is a session.items page, as the source answers it and as durable history serves it.
type Page struct {
	Items          []proto.Item `json:"items"`
	History        string       `json:"history"`
	ClearFloorSeq  *int         `json:"clear_floor_seq,omitempty"`
	FromSeq        *int         `json:"from_seq,omitempty"`
	ToSeq          *int         `json:"to_seq,omitempty"`
	CommittedToSeq *int         `json:"committed_to_seq,omitempty"`
	HasMore        *bool        `json:"has_more,omitempty"`
	NextBeforeSeq  int          `json:"next_before_seq,omitempty"`
	MoreAfter      bool         `json:"more_after,omitempty"`
	More           bool         `json:"more,omitempty"`
	StrictRead     bool         `json:"strict_read,omitempty"`
	// Partial marks missing coverage or an uncertain end, not truncated item payloads.
	Partial bool `json:"partial,omitempty"`
	// Fallback marks durable history served when the machine is offline or the live source read failed.
	// The page may lag behind live items.
	Fallback bool `json:"fallback,omitempty"`
	// TimelineEntries is present only for a negotiated timeline read and is computed before any display folding.
	TimelineEntries []timelinewire.TimelineEntryMeta `json:"timeline_entries,omitempty"`
}

func (p Page) endSeq() int {
	end := intValue(p.ToSeq)
	for _, item := range p.Items {
		end = max(end, item.Seq)
	}
	return end
}

// historyHandoffAnswer is assistant.handoff's answer as durable history reads it from the source and serves it from the
// database: the summary, whether it is partial, and the recent messages, under the names the root's mainHandoff
// (start.go) gives them. The node answers with only the summary and the recent messages, and the answer served from
// the database has always carried from, machine_id and until empty: they stay, so its bytes do not change.
type historyHandoffAnswer struct {
	From      string    `json:"from"`
	MachineID string    `json:"machine_id"`
	Until     time.Time `json:"until"`
	Summary   string    `json:"summary,omitempty"`
	Partial   bool      `json:"partial,omitempty"`
	Recent    []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	} `json:"recent,omitempty"`
}

// backgroundPendingIDs resolves the O(1) active-card set for a background fold from the root-injected fleet
// enumeration. applyBackgroundActiveBoundaries adds it to any caller-supplied set; with no injection the fold keeps
// transcript-intrinsic boundaries plus the caller's IDs.
func (s *Component) backgroundPendingIDs(machine, sid string) []string {
	if s.pendingInteractions == nil {
		return nil
	}
	return transcript.PendingToolUseIDsFromInteractions(s.pendingInteractions(machine, sid))
}

// backgroundOpenPlanIDs resolves the open plan-id set for a background fold from the root-injected plan reader. A nil
// injection leaves the fold with transcript-intrinsic boundaries only.
func (s *Component) backgroundOpenPlanIDs(ctx context.Context, machine, sid string) []string {
	if s.openPlanIDs == nil {
		return nil
	}
	return s.openPlanIDs(ctx, machine, sid)
}

// applyBackgroundActiveBoundaries unions the manager's authoritative live cards and open plans into the fold params.
// Both sets use the same additive rule, so a partial caller-supplied pending list cannot hide another active card.
func (s *Component) applyBackgroundActiveBoundaries(ctx context.Context, machine, sid string, p *Params) {
	if !p.FoldBackground && !timelineRequested(*p) {
		return
	}
	p.PendingToolUseIDs = append(p.PendingToolUseIDs, s.backgroundPendingIDs(machine, sid)...)
	p.ActivePlanIDs = append(p.ActivePlanIDs, s.backgroundOpenPlanIDs(ctx, machine, sid)...)
}

// Answer covers both manager-internal reads and hub-proxied node calls. It
// leaves live execution and strict source exports on the runtime, and serves
// user-input indexes from durable history only when coverage is complete and fresh.
func (s *Component) Answer(ctx context.Context, machine, method string, raw json.RawMessage) (result json.RawMessage, handled bool, err error) {
	if ctx.Value(histguard.SourceKey{}) != nil || histguard.LiveRead(ctx) || ctx.Value(histguard.InlineViewSourceKey{}) != nil {
		return nil, false, nil
	}
	if method != assistantwire.DeviceSessionItems && method != assistantwire.DeviceAssistantHandoff && method != "session.item" && method != "session.image" && method != proto.MethodSessionInputPreviews {
		return nil, false, nil
	}
	st := s.DB(ctx)
	if st == nil {
		return nil, false, nil
	}
	var p Params
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" || p.Strict {
		return nil, false, nil
	}
	if p.FoldBackground || timelineRequested(p) {
		s.applyBackgroundActiveBoundaries(ctx, machine, p.SessionID, &p)
	}
	defer func() {
		if handled && err == nil {
			if gone := s.host.ConversationAvailable(ctx, machine, p.SessionID); gone != nil {
				result, err = nil, gone
			}
		}
	}()
	if err := s.host.ConversationAvailable(ctx, machine, p.SessionID); err != nil {
		return nil, true, err
	}
	h, err := st.ConversationHistory(ctx, machine, p.SessionID)
	if err != nil {
		s.host.Logf("assistant: read durable history: %v", err)
		return nil, false, nil
	}
	if h == nil && !s.host.Eligible(ctx, machine, p.SessionID) {
		return nil, false, nil
	}
	frozenEnd, frozenCovered := 0, false
	if h != nil {
		frozenEnd, frozenCovered = histguard.FrozenCovered(ctx, h.History, func(from, through int) bool {
			return logread.Covers(h.Coverage, from, through)
		})
	}
	if method == proto.MethodSessionInputPreviews {
		if out, ok := s.historyInputPreviews(ctx, st, h, machine, raw); ok {
			return out, true, nil
		}
		return nil, false, nil
	}
	if method == assistantwire.DeviceSessionItems && p.UserInputs {
		if h != nil {
			if out, ok := s.historyUserInputs(ctx, st, h, p); ok {
				return out, true, nil
			}
		}
		return nil, false, nil
	}
	var c proto.Session
	var listed bool
	if h != nil {
		c, listed = s.host.ListedSession(ctx, machine, p.SessionID)
		if !listed && s.archivedAgyChanged(ctx, st, h) {
			return nil, false, nil
		}
	}
	if method == "session.item" || method == "session.image" {
		if h == nil || (method == "session.image" && p.Preview != 0) {
			return nil, false, nil
		}
		if !frozenCovered && listed && (c.Rev == 0 || c.Rev != h.Revision || s.dirty(searchKey{machine, p.SessionID})) {
			return nil, false, nil
		}
		row, err := st.ConversationItem(ctx, machine, p.SessionID, h.History, p.ItemID)
		if err != nil || row == nil || !row.Complete || isIncompleteExternalToolRow(row.Item) {
			return nil, false, nil
		}
		var result any = row.Item
		if method == "session.image" {
			if row.Item.Image == nil || row.Item.Image.Data == "" {
				return nil, false, nil
			}
			result = row.Item.Image
		}
		out, err := json.Marshal(result)
		return out, true, err
	}
	if method == assistantwire.DeviceAssistantHandoff {
		if h != nil {
			fresh := true
			if listed {
				fresh = c.Rev > 0 && c.Rev == h.Revision && !s.dirty(searchKey{machine, p.SessionID})
			}
			if fresh {
				if out, ok := s.Handoff(ctx, st, h, false, p.SkipBackground); ok {
					return out, true, nil
				}
			}
			var native json.RawMessage
			if sourceErr := s.Source(ctx, machine, method, json.RawMessage(raw), &native); sourceErr == nil {
				return native, true, nil
			}
			if ctx.Err() != nil {
				return nil, true, ctx.Err()
			}
			if out, ok := s.Handoff(ctx, st, h, true, p.SkipBackground); ok {
				if !fresh || s.MachineOffline(ctx, machine) {
					var handoff historyHandoffAnswer
					if json.Unmarshal(out, &handoff) == nil {
						handoff.Partial = true
						out, _ = json.Marshal(handoff)
					}
				}
				return out, true, nil
			}
		}
		return nil, false, nil
	}
	// Known current revision gives the latest end; an offline node may still have a
	// durable end, but cannot prove it has not appended since then.
	fresh := true
	offline := false
	if h != nil {
		offline = s.MachineOffline(ctx, machine)
		if listed {
			fresh = c.Rev > 0 && h.Revision == c.Rev && !s.dirty(searchKey{machine, p.SessionID})
		}
		pageHistory := h
		if frozenCovered {
			// Retired frozen segments are immutable within [1..frozenEnd] under their verified
			// generation: serve straight from Postgres even if post-freeze bytes moved c.Rev or
			// marked durable history dirty, avoiding live multi-megabyte JSONL re-parses on the node.
			fresh = true
			copied := *h
			end := frozenEnd
			copied.TailSeq = &end
			pageHistory = &copied
		}
		if pageHistory.TailSeq != nil {
			if out, coveragePartial, payloadIncomplete, ok := s.historyPage(ctx, st, pageHistory, p, fresh || offline, offline && !frozenCovered); ok {
				if offline && !frozenCovered {
					out = partialHistoryPage(out)
					coveragePartial = true
				}
				histguard.RecordPageMeta(ctx, coveragePartial, payloadIncomplete)
				return out, true, nil
			}
		}
		if !fresh && !offline && !frozenCovered && listed && method == assistantwire.DeviceSessionItems &&
			newestHistoryRead(p) && h.History != "" && h.TailSeq != nil && *h.TailSeq > 0 {
			res := s.catchUpHistoryDelta(ctx, st, machine, p.SessionID, h)
			switch res.kind {
			case deltaPersisted:
				if res.updated != nil {
					h = res.updated
					if res.commitPending {
						// Only the committed prefix landed; the live projection tail is not exported yet. Keep the
						// change pending (do not noteDeltaSynced), wake the sweep for a later settle, and fall through
						// to the live source read so the projection tail is displayed immediately at this revision.
						s.Wake()
						s.startDeltaUpgrade(ctx, st, machine, p.SessionID, h, res)
						break
					}
					if res.summaryPending {
						s.Wake()
					} else {
						s.noteDeltaSynced(searchKey{machine, p.SessionID}, res.change, res.revision)
					}
					s.startDeltaUpgrade(ctx, st, machine, p.SessionID, h, res)
					if out, coveragePartial, payloadIncomplete, ok := s.historyPage(ctx, st, h, p, true, false); ok {
						histguard.RecordPageMeta(ctx, coveragePartial, payloadIncomplete)
						return out, true, nil
					}
				}
				// Not enough stored turns coverage: read the full source page below.
			case deltaSourceError:
				if ctx.Err() != nil {
					return nil, true, ctx.Err()
				}
				// The bounded delta read failed while the caller still has time: use the ordinary full source
				// read below with the caller's remaining deadline, as before this delta path existed.
			case deltaPersistError:
				// Database failure while storing the delta: keep the runtime read path below.
			case deltaFallback:
				// Generation change, rewind, clear floor, overflow or too little coverage: read the source as before.
			}
		}
	}
	params := map[string]any{}
	_ = json.Unmarshal(raw, &params)
	delete(params, "fold_work")       // persist source blocks, never display folds
	delete(params, "fold_background") // persist raw rounds, never display the background placeholder
	delete(params, timelinewire.MetaQuery)
	delete(params, timelinewire.FoldClassesQuery)
	// The source node needs the larger internal raw scan budget to cross dozens of compressed patrol rounds in one
	// turns request; the manager folds the raw page afterwards. Unknown to older nodes, which keep the 2000 default.
	if (p.FoldBackground || p.FoldClasses != "") && p.Turns > 0 && p.After == nil && p.Through == nil && p.Before == nil {
		params["turn_raw_limit"] = transcript.BackgroundRawScanLimit
	}
	sourceRevision := int64(0)
	if current, known := s.host.ListedSession(ctx, machine, p.SessionID); known {
		sourceRevision = current.Rev
	}
	source, err := s.SharedRead(ctx, machine, params)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		if h != nil && (fresh || offline) {
			if out, _, payloadIncomplete, ok := s.historyPage(ctx, st, h, p, true, true); ok {
				out = partialHistoryPage(out)
				histguard.RecordPageMeta(ctx, true, payloadIncomplete)
				return out, true, nil
			}
		}
		if h != nil && !fresh && !offline {
			// The node is online and durable history is already known stale/dirty; refuse to
			// serve an outdated Postgres snapshot as HTTP 200 over a transient RPC error.
			s.Wake()
		}
		return nil, true, err
	}
	select {
	case <-s.historyRememberLater(ctx, st, machine, p.SessionID, h, p, source, sourceRevision):
	case <-time.After(historyStoreWait):
	case <-ctx.Done():
	}
	source = FinalizePage(source, p)
	out, err := json.Marshal(source)
	return out, true, err
}

// FinalizePage projects timeline metadata from the raw page and then applies the legacy display transforms. The
// metadata is computed before folding so its anchors still describe the source round. Unnegotiated pages never gain
// a field or change their item behavior.
func FinalizePage(page Page, p Params) Page {
	tailTruncated := pageTailTruncated(page, p)
	if timelineRequested(p) {
		opts := backgroundFoldOptions(page.Items, p).WithPageTailTruncated(tailTruncated)
		page.TimelineEntries = transcript.TimelineEntries(page.Items, opts)
	}
	page.Items = finalizeItems(page.Items, p, tailTruncated)
	return page
}

// pageTailTruncated reports that newer items beyond the loaded page were not part of this read, so its final round
// cannot claim a stable complete range. A forward cursor is likewise not an ordinary latest-tail read.
func pageTailTruncated(page Page, p Params) bool {
	return page.MoreAfter || page.More || p.Before != nil && *p.Before > 0 || p.Through != nil || p.After != nil
}

func timelineRequested(p Params) bool {
	return p.TimelineMeta || p.FoldClasses != ""
}

func backgroundFoldOptions(items []proto.Item, p Params) transcript.BackgroundFoldOptions {
	return transcript.NewBackgroundFoldOptions(p.PendingToolUseIDs, transcript.TailRoundLive(items)).
		WithActivePlanIDs(p.ActivePlanIDs)
}

func selectedFoldClasses(raw string) map[timelinewire.TimelineEntryClass]bool {
	if raw == "" {
		return nil
	}
	selected := map[timelinewire.TimelineEntryClass]bool{}
	for _, part := range strings.Split(raw, ",") {
		class := timelinewire.TimelineEntryClass(strings.TrimSpace(part))
		if class.Valid() && class != timelinewire.TimelineEntryClassUnknown && class != timelinewire.TimelineEntryClassProtected {
			selected[class] = true
		}
	}
	return selected
}

// FinalizeItems folds the work and strips the image data of a page's items as p asks. Background folding runs first
// across whole rounds, so a background placeholder never leaves nested in-turn folds behind; ordinary real-user
// turns then go through the existing FoldWork rules unchanged.
func FinalizeItems(items []proto.Item, p Params) []proto.Item {
	return finalizeItems(items, p, pageTailTruncated(Page{}, p))
}

func finalizeItems(items []proto.Item, p Params, tailTruncated bool) []proto.Item {
	latest := p.Before == nil || *p.Before <= 0
	if (p.FoldBackground || p.FoldClasses != "") && p.After == nil && p.Through == nil && !p.Strict {
		opts := backgroundFoldOptions(items, p).WithPageTailTruncated(tailTruncated)
		if p.FoldClasses != "" {
			items = transcript.FoldBackgroundSelected(items, opts, selectedFoldClasses(p.FoldClasses))
		} else {
			items = transcript.FoldBackground(items, opts)
		}
	}
	if p.FoldWork && p.After == nil && p.Through == nil {
		if latest {
			items = transcript.FoldWorkLatest(items)
		} else {
			items = transcript.FoldWork(items)
		}
	}
	if p.LazyImages {
		items = proto.WithoutImageData(items)
	}
	return items
}

// SharedRead reads a page from the source once for every identical request in flight, and decodes it once. The
// web, the phone and a second tab open on one active conversation ask for its newest page at the same moment; each used
// to read it from the node, and then to decode its own copy. Distinct pages of one conversation are read a few at a
// time, and every reader still gives up at its own deadline (histguard.Reads). A reader whose context routes the read
// differently (a logical conversation's physical source) shares only with readers routed the same way.
func (c *Component) SharedRead(ctx context.Context, machine string, params map[string]any) (Page, error) {
	var page Page
	key, err := json.Marshal(struct {
		Machine string         `json:"m"`
		Logical bool           `json:"l,omitempty"`
		Only    bool           `json:"o,omitempty"`
		Params  map[string]any `json:"p"`
	}{machine, ctx.Value(histguard.LogicalSourceKey{}) != nil, ctx.Value(histguard.LogicalHistoryOnlyKey{}) != nil, params})
	if err != nil {
		return page, c.Source(ctx, machine, assistantwire.DeviceSessionItems, params, &page)
	}
	sid, _ := params["session_id"].(string)
	return c.history.reads.Do(ctx, c.host.RunCtx(), string(key), machine+"\x00"+sid, func(readCtx context.Context) (read Page, err error) {
		readCtx, _ = devicelist.LiveContext(readCtx)
		err = c.Source(readCtx, machine, assistantwire.DeviceSessionItems, params, &read)
		return read, err
	}, func(shared Page) Page {
		shared.Items = slices.Clone(shared.Items) // folded and stripped per request afterwards
		return shared
	})
}

// historyRememberLater stores a page a reader fetched from the source in the background and returns a channel closed
// when the store ends; the reader waits for it at most historyStoreWait. Storing can take most of
// historyPersistTimeout (up to 16 full-text upgrades read one by one from the node, a check page, then the write), and
// an active conversation's durable copy is behind on every read: an 80 MB transcript's newest page used to answer in
// 10–30 s, past the hub's 30 s deadline. One store per conversation runs at a time; a page arriving while one runs is
// left to the background sweep, which reads only what the database does not have.
func (c *Component) historyRememberLater(ctx context.Context, st PageStore, machine, sid string, previous *db.ConversationHistory, p Params, page Page, revision int64) <-chan struct{} {
	ended := make(chan struct{})
	k, release := searchKey{machine, sid}, func(func()) {}
	ok := !c.history.pressure.Holding(c.historyNow())
	if ok {
		release, ok = c.history.persisting.TryAcquire(k)
	}
	if !ok {
		c.Wake()
		close(ended)
		return ended
	}
	c.history.mu.Lock()
	done := c.history.remembered
	c.history.mu.Unlock()
	ctx, _ = devicelist.LiveContext(ctx)
	ctx = db.Background(context.WithoutCancel(ctx)) // historyRemember bounds itself and stops with the service; folds never edit items
	go func() {
		defer close(ended)
		defer release(c.Wake)
		tail := (p.Before == nil || *p.Before <= 0) && p.Through == nil && !page.MoreAfter
		err := histguard.PersistWithRetry(previous, page.History, tail, revision,
			func(prev *db.ConversationHistory, rev int64) error {
				return c.Remember(ctx, st, machine, sid, prev, p, page, rev)
			},
			func() (*db.ConversationHistory, string, int64, bool) {
				latest, rerr := st.ConversationHistory(ctx, machine, sid)
				if rerr != nil || latest == nil {
					return nil, "", 0, false
				}
				return latest, latest.History, latest.Revision, true
			},
			func(e error) bool { return errors.Is(e, db.ErrConversationHistoryChanged) },
			func(e error) bool { return errors.Is(e, ErrGenerationUnavailable) },
			func() { c.historyMarkDirty(machine, sid); c.Wake() },
		)
		if err != nil && !errors.Is(err, ErrGenerationUnavailable) {
			c.host.Logf("assistant: persist history page: %v", err)
		}
		release(c.Wake)
		if done != nil {
			done(k, err)
		}
	}()
	return ended
}

func (c *Component) historyMarkDirty(machine, sid string) {
	c.history.mu.Lock()
	if c.history.changes == nil {
		c.history.changes = map[searchKey]uint64{}
	}
	for _, alias := range c.host.PhysicalAliases(machine) {
		c.history.changes[searchKey{alias, sid}]++
	}
	c.history.mu.Unlock()
}

// MarkChanged counts a change of machine's conversation sid that no event told of (a rewind), so the next sweep
// reads it again.
func (c *Component) MarkChanged(machine, sid string) {
	c.history.mu.Lock()
	if c.history.changes == nil {
		c.history.changes = map[searchKey]uint64{}
	}
	c.history.changes[searchKey{machine: machine, session: sid}]++
	c.history.mu.Unlock()
}

func partialHistoryPage(raw json.RawMessage) json.RawMessage {
	var page Page
	if json.Unmarshal(raw, &page) != nil {
		return raw
	}
	page.Partial = true
	page.Fallback = true
	out, err := json.Marshal(page)
	if err != nil {
		return raw
	}
	return out
}

// MachineOffline says whether machine is neither online nor reachable; false for a machine the hub does not list.
func (c *Component) MachineOffline(ctx context.Context, machine string) bool {
	for _, d := range c.host.DeviceList(ctx) {
		if d.ID == machine {
			return !d.Online && !d.Reachable
		}
	}
	return false
}

func isIncompleteExternalToolRow(it proto.Item) bool {
	return it.Kind == proto.KindToolResult && transcript.IsAntigravityExternalOutputNotice(it.Text)
}

func historyItem(row logwire.Item, h *db.ConversationHistory) proto.Item {
	it := row.Item
	if row.Complete && isIncompleteExternalToolRow(it) {
		it.FullSize = max(it.FullSize, len(it.Text))
		row.Complete = false
	}
	if !row.Complete {
		it.Stored = &proto.StoredItem{Complete: false, SourceBytes: row.SourceBytes,
			MachineID: h.MachineID, SessionID: h.SessionID, History: h.History, ItemID: it.ID}
	}
	return it
}

func (c *Component) historyPage(ctx context.Context, st PageStore, h *db.ConversationHistory, p Params, fresh, allowPartial bool) (out json.RawMessage, coveragePartial, payloadIncomplete, ok bool) {
	unknownTail := h.TailSeq == nil
	if unknownTail {
		if !fresh || len(h.Coverage) == 0 {
			return nil, false, false, false
		}
		copy := *h
		end := h.Coverage[len(h.Coverage)-1].Through
		copy.TailSeq = &end
		h = &copy
	}
	// Any source change may be a rewind, even when the file grew. Verify the
	// generation before using old ranges; offline fallback is explicitly partial.
	if !fresh {
		return nil, false, false, false
	}
	from, through, newest, validWindow := histguard.PageWindow(*h.TailSeq, p.After, p.From, p.Through, p.Before)
	if !validWindow {
		return nil, false, false, false
	}
	var span *logwire.Range
	for _, r := range h.Coverage {
		back := newest && (r.From < through || (through == 0 && r.From == 0)) && r.Through >= through
		forward := !newest && r.From <= from && (r.Through > from || (from == *h.TailSeq && r.Through == from))
		if back || forward {
			copy := r
			span = &copy
			break
		}
	}
	if span == nil {
		return nil, false, false, false
	}
	requestedFrom, requestedThrough := from, through
	from, through = max(from, span.From), min(through, span.Through)
	backgroundScan := p.FoldBackground && p.Turns > 0 && newest
	limit := histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
	if backgroundScan {
		// Background compression spends one output slot per whole patrol round, so the internal raw scan needs the
		// full bounded allowance (up to the store's 10000-row cap) to cross 29+ rounds.
		limit = transcript.BackgroundRawScanLimit
		if p.TurnRawLimit > 0 && p.TurnRawLimit <= transcript.BackgroundRawScanLimit {
			limit = p.TurnRawLimit
		}
	}
	read, cancel := c.DurableRead(ctx)
	rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, from, through, limit, newest)
	cancel()
	if err != nil {
		c.historyDurableReadFailed(ctx, read, h, "page", err)
		return nil, false, false, false
	}
	windowRows := rows
	if p.Turns > 0 && newest {
		start, seen := len(rows), 0
		if backgroundScan {
			// ConversationItems returns the bounded newest window in ascending seq order; scan it backwards with
			// the shared raw scanner so background rounds count as one output slot instead of consuming the budget.
			raw := make([]proto.Item, len(rows))
			for i := range rows {
				raw[i] = rows[i].Item
			}
			ascStart, promptSeen, capped := transcript.ScanBackgroundTurnWindow(raw, min(p.Turns, 10), transcript.BackgroundRawScanLimit)
			seen = promptSeen
			if capped {
				// The raw scan cap stopped early: keep every bounded raw row as the compressed summary and mark older.
				start = 0
			} else {
				start = ascStart
			}
			for start > 0 && rows[start].Item.Seq == rows[start-1].Item.Seq {
				start--
			}
		} else {
			for start > 0 && seen < min(p.Turns, 10) {
				start--
				if transcript.IsPagePrompt(rows[start].Item) {
					seen++
				}
			}
			for start > 0 && rows[start].Item.Seq == rows[start-1].Item.Seq {
				start--
			}
		}
		if !allowPartial && seen < min(p.Turns, 10) && len(rows) < limit && from > requestedFrom {
			return nil, false, false, false
		}
		windowRows = rows[start:]
		if start > 0 {
			from = max(from, windowRows[0].Item.Seq-1)
		}
	}
	// A covered suffix or prefix does not prove a larger requested window. Fill
	// it from the source while online; retain partial data when the source fails.
	if !allowPartial && len(rows) < limit && (p.Turns <= 0 || !newest) {
		if (newest && from > requestedFrom) || (!newest && through < requestedThrough) {
			return nil, false, false, false
		}
	}
	items := make([]proto.Item, 0, len(windowRows))
	for _, row := range windowRows {
		incomplete := !row.Complete || isIncompleteExternalToolRow(row.Item)
		payloadIncomplete = payloadIncomplete || incomplete
		if histguard.NeedsLiveImageHydration(h.SessionID, p.LazyImages, row.Complete, row.SourceBytes, logwire.MaxItemBytes, row.Item) {
			return nil, false, false, false
		}
		items = append(items, historyItem(row, h))
	}
	pageFrom, pageTo := from, through
	if len(items) > 0 {
		if newest && len(rows) >= limit {
			pageFrom = max(from, items[0].Seq-1)
		}
		if !newest && len(rows) >= limit {
			pageTo = items[len(items)-1].Seq
		}
	}
	hasMore := pageFrom > 0
	coveragePartial = unknownTail || !logread.Covers(h.Coverage, 0, *h.TailSeq)
	answer := Page{Items: items, History: h.History, ToSeq: &pageTo,
		Partial: coveragePartial}
	if newest {
		answer.HasMore = &hasMore
	} else {
		answer.FromSeq = &pageFrom
		answer.MoreAfter = pageTo < *h.TailSeq
	}
	if p.Through != nil {
		answer.More = pageTo < min(*p.Through, *h.TailSeq)
		answer.MoreAfter = false
	}
	answer = FinalizePage(answer, p)
	out, err = json.Marshal(answer)
	return out, coveragePartial, payloadIncomplete, err == nil
}

type tailFencedSummaryStore interface {
	PutConversationSummaryAtTail(context.Context, string, string, string, int64, int, string) error
}

// putHistorySummary stores a handoff summary, fencing it to the exact stored tail when the store supports it so an
// older compaction summary cannot verify for a newer same-generation tail boundary.
func putHistorySummary(ctx context.Context, st PageStore, machine, sid, history string, revision int64, tailSeq *int, summary string) error {
	if tailSeq != nil {
		if fenced, ok := st.(tailFencedSummaryStore); ok {
			return fenced.PutConversationSummaryAtTail(ctx, machine, sid, history, revision, *tailSeq, summary)
		}
	}
	return st.PutConversationSummary(ctx, machine, sid, history, revision, summary)
}

type compactInputIndex interface {
	Add([]proto.Item)
	Index(string) proto.UserInputIndex
}

type highlightStore interface {
	ConversationHighlights(context.Context, string, string, string, int, []string, []string) (proto.UserInputIndex, error)
}

type navigationIndexStore interface {
	ConversationNavigationIndex(context.Context, string, string, string, int, bool, bool, []string, []string) (db.NavigationIndexResult, error)
}

type navigationPreviewStore interface {
	ConversationNavigationPreviews(context.Context, string, string, string, proto.InputPreviewRequest) (db.NavigationPreviewResult, error)
}

type navigationBackfillStore interface {
	BackfillConversationNavigation(context.Context, string, string, string, int) (bool, error)
}

// historyInputPreviews serves session.input_previews from the lightweight PostgreSQL projection for
// covered frozen segments and fresh/synced histories, falling back to the source for live tails or gaps.
func (s *Component) historyInputPreviews(ctx context.Context, st PageStore, h *db.ConversationHistory, machine string, raw json.RawMessage) (json.RawMessage, bool) {
	var req proto.InputPreviewRequest
	if json.Unmarshal(raw, &req) != nil || req.SessionID == "" || !req.Valid() || h == nil || h.History == "" {
		return nil, false
	}
	if req.History != "" && req.History != h.History {
		return nil, false
	}
	if ctx.Value(histguard.SourceKey{}) != nil || histguard.LiveRead(ctx) || ctx.Value(histguard.InlineViewSourceKey{}) != nil {
		return nil, false
	}
	sid := string(req.SessionID)
	frozen := req.BeforeSeq > 0 && (ctx.Value(histguard.LogicalSourceKey{}) != nil || histguard.HasFrozenSegment(ctx))
	if frozen {
		if histguard.HasFrozenSegment(ctx) {
			if _, ok := histguard.FrozenCovered(ctx, h.History, func(from, through int) bool {
				return logread.Covers(h.Coverage, from, through)
			}); !ok {
				return nil, false
			}
		}
	} else {
		if h.TailSeq == nil || s.MachineOffline(ctx, machine) || s.dirty(searchKey{machine, sid}) {
			return nil, false
		}
		if c, known := s.host.ListedSession(ctx, machine, sid); known {
			if c.Rev == 0 || h.Revision != c.Rev {
				return nil, false
			}
		} else if ctx.Value(histguard.LogicalSourceKey{}) == nil {
			return nil, false
		}
	}
	navStore, ok := st.(navigationPreviewStore)
	if !ok {
		return nil, false
	}
	read, cancel := s.DurableRead(ctx)
	defer cancel()
	res, err := navStore.ConversationNavigationPreviews(read, machine, sid, h.History, req)
	if err != nil {
		if errors.Is(err, db.ErrConversationHistoryChanged) {
			return nil, false
		}
		s.historyDurableReadFailed(ctx, read, h, "input previews", err)
		return nil, false
	}
	if res.Backfill {
		s.promptNavigationBackfill(machine, sid)
	}
	if !res.Covered || !res.Previews.Matches(req) {
		return nil, false
	}
	out, err := json.Marshal(res.Previews)
	return out, err == nil
}

// historyUserInputs serves user_inputs=1 directly from durable conversation_items
// when [0, end] is completely covered, fresh against the live session revision,
// and every item that affects the projection retains its semantic fields.
func (s *Component) historyUserInputs(ctx context.Context, st PageStore, h *db.ConversationHistory, p Params) (json.RawMessage, bool) {
	if h == nil || h.History == "" || h.TailSeq == nil {
		return nil, false
	}
	frozenScope := p.Before != nil && *p.Before > 0 && (ctx.Value(histguard.LogicalSourceKey{}) != nil || histguard.HasFrozenSegment(ctx))
	if frozenScope {
		if histguard.HasFrozenSegment(ctx) {
			if _, ok := histguard.FrozenCovered(ctx, h.History, func(from, through int) bool {
				return logread.Covers(h.Coverage, from, through)
			}); !ok {
				return nil, false
			}
		}
	} else {
		if s.MachineOffline(ctx, h.MachineID) || s.dirty(searchKey{h.MachineID, h.SessionID}) {
			return nil, false
		}
		if c, known := s.host.ListedSession(ctx, h.MachineID, h.SessionID); known {
			if c.Rev == 0 || h.Revision != c.Rev {
				return nil, false
			}
		} else if ctx.Value(histguard.LogicalSourceKey{}) == nil || p.Before == nil || *p.Before <= 0 {
			return nil, false
		}
	}
	end := *h.TailSeq
	if p.Before != nil && *p.Before > 0 {
		if *p.Before-1 > end {
			return nil, false
		}
		end = *p.Before - 1
	}
	if !logread.Covers(h.Coverage, 0, end) {
		return nil, false
	}
	read, cancel := s.DurableRead(ctx)
	defer cancel()
	if navStore, ok := st.(navigationIndexStore); ok {
		res, err := navStore.ConversationNavigationIndex(read, h.MachineID, h.SessionID, h.History, end,
			p.MetaOnly, p.Highlights, p.PendingToolUseIDs, p.StarredItemIDs)
		if err != nil {
			if errors.Is(err, db.ErrConversationHistoryChanged) {
				return nil, false
			}
			s.historyDurableReadFailed(ctx, read, h, "user inputs", err)
			return nil, false
		}
		if res.Covered {
			if res.Index.History == "" {
				res.Index.History = h.History
			}
			out, err := json.Marshal(res.Index)
			return out, err == nil
		}
		if res.Backfill {
			s.promptNavigationBackfill(h.MachineID, h.SessionID)
		}
	}
	if projected, ok := st.(highlightStore); ok && p.MetaOnly && p.Highlights {
		index, err := projected.ConversationHighlights(read, h.MachineID, h.SessionID, h.History, end, p.PendingToolUseIDs, p.StarredItemIDs)
		if err != nil {
			s.historyDurableReadFailed(ctx, read, h, "user inputs", err)
			return nil, false
		}
		out, err := json.Marshal(index)
		return out, err == nil
	}
	const (
		batchLimit = 5000
		maxBatches = 20
	)
	var compact compactInputIndex
	if p.MetaOnly {
		if p.Highlights {
			compact = transcript.NewCompactHighlightIndex(p.PendingToolUseIDs, p.StarredItemIDs)
		} else {
			compact = &transcript.CompactInputIndex{}
		}
	}
	var all []proto.Item
	after := 0
	for batch := 0; after < end; batch++ {
		if batch >= maxBatches {
			return nil, false
		}
		rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, after, end, batchLimit, false)
		if err != nil {
			s.historyDurableReadFailed(ctx, read, h, "user inputs", err)
			return nil, false
		}
		if len(rows) == 0 {
			break
		}
		chunk := make([]proto.Item, 0, len(rows))
		for _, row := range rows {
			if !logread.UserInputRowSafe(row, p.MetaOnly && !p.Highlights) {
				return nil, false
			}
			chunk = append(chunk, row.Item)
		}
		if compact != nil {
			compact.Add(chunk)
		} else {
			all = append(all, chunk...)
		}
		lastSeq := rows[len(rows)-1].Item.Seq
		if lastSeq <= after {
			return nil, false
		}
		after = lastSeq
		if len(rows) < batchLimit {
			break
		}
	}
	var index proto.UserInputIndex
	switch {
	case compact != nil:
		index = compact.Index(h.History)
	case p.Highlights:
		positions := transcript.UserInputPositionsWithHighlights(all, false, p.PendingToolUseIDs, p.StarredItemIDs)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		index = proto.UserInputIndex{Total: len(positions), Inputs: positions, History: h.History}
	default:
		positions := transcript.UserInputPositions(all)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		index = proto.UserInputIndex{Total: len(positions), Inputs: positions, History: h.History}
	}
	if h.ClearFloorSeq != nil {
		floor := *h.ClearFloorSeq
		kept := make([]proto.UserInputPosition, 0, len(index.Inputs))
		for _, pos := range index.Inputs {
			if pos.Seq > floor {
				kept = append(kept, pos)
			}
		}
		index.Inputs = kept
		index.Total = len(kept)
		index.ClearFloorSeq = &floor
	}
	out, err := json.Marshal(index)
	return out, err == nil
}

// promptNavigationBackfill queues bounded background projection backfill for a conversation whose
// durable history predates the lightweight navigation table, without blocking foreground reads.
func (s *Component) promptNavigationBackfill(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	if run := s.host.RunCtx(); run != nil && run.Err() != nil {
		return
	}
	s.history.mu.Lock()
	if s.history.navPending == nil {
		s.history.navPending = map[searchKey]struct{}{}
	}
	s.history.navPending[searchKey{machine, sid}] = struct{}{}
	start := !s.history.navWorker
	if start {
		s.history.navWorker = true
	}
	s.history.mu.Unlock()
	if start {
		go s.navigationBackfillWorker()
	}
}

func (s *Component) navigationBackfillWorker() {
	run := s.host.RunCtx()
	if run == nil {
		run = context.Background()
	}
	for {
		s.history.mu.Lock()
		if len(s.history.navPending) == 0 || run.Err() != nil {
			s.history.navWorker = false
			s.history.navPending = nil
			s.history.mu.Unlock()
			return
		}
		var key searchKey
		for k := range s.history.navPending {
			key = k
			break
		}
		delete(s.history.navPending, key)
		s.history.mu.Unlock()
		ctx, cancel := context.WithTimeout(run, historyPersistTimeout)
		s.backfillNavigationConversation(ctx, key)
		cancel()
	}
}

// maybePromptNavigationBackfill upgrades a completed legacy durable history in the background
// when its navigation projection does not yet cover the stored range.
func (s *Component) maybePromptNavigationBackfill(st PageStore, machine, sid string, h *db.ConversationHistory) {
	if _, ok := st.(navigationBackfillStore); !ok || h == nil || h.History == "" {
		return
	}
	if h.NavigationHistory == h.History {
		end := 0
		if h.TailSeq != nil {
			end = *h.TailSeq
		} else {
			for _, r := range h.Coverage {
				end = max(end, r.Through)
			}
		}
		// Coverage ranges are (From, Through], so the exclusive lower bound passed to Covers is the clear floor
		// itself: a range whose From is the first visible seq does not prove that seq and must schedule backfill.
		from := 0
		if h.ClearFloorSeq != nil && *h.ClearFloorSeq > 0 {
			from = *h.ClearFloorSeq
		}
		if end <= from || logread.Covers(h.NavigationCoverage, from, end) {
			return
		}
	}
	s.promptNavigationBackfill(machine, sid)
}

func (s *Component) backfillNavigationConversation(ctx context.Context, key searchKey) {
	raw := s.host.Store()
	if raw == nil {
		return
	}
	st, ok := raw.(PageStore)
	if !ok {
		return
	}
	backfill, ok := st.(navigationBackfillStore)
	if !ok {
		return
	}
	h, err := st.ConversationHistory(ctx, key.machine, key.session)
	if err != nil || h == nil || h.History == "" {
		return
	}
	for page := 0; page < 64; page++ {
		if ctx.Err() != nil {
			return
		}
		more, err := backfill.BackfillConversationNavigation(ctx, key.machine, key.session, h.History, 500)
		if err != nil || !more {
			return
		}
	}
	s.history.mu.Lock()
	if run := s.host.RunCtx(); run == nil || run.Err() == nil {
		if s.history.navPending == nil {
			s.history.navPending = map[searchKey]struct{}{}
		}
		s.history.navPending[key] = struct{}{}
		if !s.history.navWorker {
			s.history.navWorker = true
			go s.navigationBackfillWorker()
		}
	}
	s.history.mu.Unlock()
}

// Remember stores only coverage the source page proves. No content-equality deduplication.
func (c *Component) Remember(ctx context.Context, st PageStore, machine, sid string, previous *db.ConversationHistory, p Params, page Page, revision int64) error {
	if page.History == "" {
		return ErrGenerationUnavailable
	}
	// Detach persistence from a nearly exhausted caller deadline (such as a slow
	// session.items HTTP request) so an already-fetched page can finish item
	// upgrades and DB persistence while still canceling promptly on service stop.
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), historyPersistTimeout)
	defer cancelPersist()
	if runCtx := c.host.RunCtx(); runCtx.Done() != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
		stop := context.AfterFunc(runCtx, cancelPersist)
		defer stop()
	}
	if err := c.host.ConversationAvailable(persistCtx, machine, sid); err != nil {
		return err
	}
	from := 0
	if p.After != nil {
		from = max(0, *p.After)
	}
	if p.Through != nil {
		from = max(0, intValue(p.From)-1)
	}
	if page.FromSeq != nil {
		from = *page.FromSeq
	}
	if p.After == nil && page.FromSeq == nil && (page.HasMore == nil || *page.HasMore) && len(page.Items) > 0 {
		from = max(0, page.Items[0].Seq-1)
	}
	through := page.endSeq()
	if page.ToSeq != nil && through < from {
		// The source ends before the reader's cursor, which is from an earlier numbering of it: what the page
		// proves is that end. Stored at the cursor, the tail would claim lines the source does not have.
		from = through
	}
	through = max(from, through)
	// Bound durable coverage to the contiguous committed prefix. Items past committed_to_seq are a live
	// projection: they are still returned to the reader below, but are not persisted as committed history, so
	// coverage, tail_seq, navigation and search never advance over them.
	persistItems, persistThrough, fullyCommitted := committedPersistPrefix(page.Items, page.CommittedToSeq, through)
	expected, history := "", page.History
	if previous != nil {
		expected = previous.History
		if history == "" {
			history = expected
		}
	}
	if previous != nil && history != expected && from != 0 {
		return db.ErrConversationHistoryChanged
	}
	tail := (p.Before == nil || *p.Before <= 0) && p.Through == nil && !page.MoreAfter && fullyCommitted
	items := append([]proto.Item(nil), persistItems...)
	// A watermark-bounded page with an uncommitted tail and no newly committed sequence has nothing durable to
	// write: skip the store rather than writing an invalid empty range (the full live page is still shown by the
	// caller). When the page's proven end is fully committed, an empty equal-range page confirms tail_seq and
	// advances revision just as runtimes without a watermark do.
	//
	// A generation replacement is the exception: even with an empty committed prefix it must reach
	// PutConversationPage so the new history atomically replaces the old generation's coverage/items/navigation
	// (the transaction deletes the old rows). Returning early would leave the previous generation's state live.
	generationSwitch := previous != nil && page.History != expected
	if page.CommittedToSeq != nil && (len(items) == 0 || persistThrough <= from) {
		if !generationSwitch {
			if !fullyCommitted {
				return nil
			}
		} else {
			probeCtx, cancelProbe := context.WithTimeout(persistCtx, historyUpgradeTimeout)
			generation, err := c.Generation(probeCtx, machine, sid, persistThrough)
			cancelProbe()
			if err != nil {
				return err
			}
			if generation == "" {
				return ErrGenerationUnavailable
			}
			if generation != page.History {
				return db.ErrConversationHistoryChanged
			}
		}
	}
	through = persistThrough
	upgradeCtx, cancelUpgrades := context.WithTimeout(persistCtx, historyUpgradeTimeout)
	defer cancelUpgrades()
	upgrades := 0
	for i := range items {
		it := &items[i]
		if it.ID == "" {
			return errors.New("source item has no stable identity")
		}
		// Full source text below the storage limit is worth recovering; oversized
		// output remains a reference and cannot turn a page into an unbounded fetch.
		if (it.FullSize > 0 && it.FullSize <= logwire.MaxItemBytes || it.FullSize == 0 && isIncompleteExternalToolRow(*it)) && upgrades < 16 && upgradeCtx.Err() == nil {
			upgrades++
			var full proto.Item
			if err := c.Source(upgradeCtx, machine, "session.item", map[string]any{"session_id": sid, "item_id": it.ID}, &full); err == nil && full.ID == it.ID && full.Seq == it.Seq && !isIncompleteExternalToolRow(full) {
				*it = full
			}
		}
	}
	if upgrades > 0 {
		generation, err := c.Generation(upgradeCtx, machine, sid, through)
		if err != nil {
			// Discard payload upgrades but keep the committed-prefix cap.
			items = append([]proto.Item(nil), persistItems...)
		} else if generation != "" && generation != page.History {
			return db.ErrConversationHistoryChanged
		}
	}
	return st.PutConversationPage(persistCtx, db.ConversationPage{MachineID: machine, SessionID: sid, History: history, ExpectedHistory: expected,
		Revision: revision, FromSeq: from, ThroughSeq: through, Tail: tail, ClearFloorSeq: page.ClearFloorSeq, Items: items})
}

// Handoff is assistant.handoff read from durable history; skipBackground leaves the background rounds out of
// the recent messages (prompts.BackgroundRounds, assistant.main_handoff_skips_background).
func (c *Component) Handoff(ctx context.Context, st PageStore, h *db.ConversationHistory, allowPartial, skipBackground bool) (json.RawMessage, bool) {
	if h.TailSeq == nil {
		return nil, false
	}
	partial := !h.SummaryKnown || !logread.Covers(h.Coverage, 0, *h.TailSeq)
	if partial && !allowPartial {
		return nil, false
	}
	read, cancel := c.DurableRead(ctx)
	rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, 0, *h.TailSeq, 500, true)
	cancel()
	if err != nil {
		c.historyDurableReadFailed(ctx, read, h, "handoff", err)
		return nil, false
	}
	result := historyHandoffAnswer{Summary: h.Summary, Partial: partial}
	afterCompact := 0
	for _, row := range rows {
		if row.Item.Compact != nil {
			afterCompact = max(afterCompact, row.Item.Seq)
		}
	}
	var rounds prompts.BackgroundRounds
	for _, row := range rows {
		it := row.Item
		background := rounds.In(it)
		if !row.Complete {
			result.Partial = true
			if !allowPartial {
				return nil, false
			}
		}
		if skipBackground && background {
			continue
		}
		if !row.Complete || it.Seq <= afterCompact || it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
			continue
		}
		text := strings.TrimSpace(transcript.StripInjected(it.Text))
		if text == "" {
			continue
		}
		result.Recent = append(result.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{it.Role, textfmt.Clip(text, 800)})
	}
	if len(result.Recent) > 12 {
		result.Recent = result.Recent[len(result.Recent)-12:]
	}
	total := 0
	for i := len(result.Recent) - 1; i >= 0; i-- {
		total += len([]rune(result.Recent[i].Text))
		if total > 6000 {
			result.Recent = result.Recent[i+1:]
			break
		}
	}
	if len(result.Recent) == 0 && result.Summary == "" {
		return nil, false
	}
	out, err := json.Marshal(result)
	return out, err == nil
}

// Known says whether durable history has stored anything of machine's conversation sid.
func (c *Component) Known(ctx context.Context, machine, sid string) bool {
	st := c.DB(ctx)
	if st == nil {
		return false
	}
	h, err := st.ConversationHistory(ctx, machine, sid)
	return err == nil && h != nil
}

// Wake asks the history loop for a sweep now rather than at its next tick.
func (c *Component) Wake() {
	c.history.mu.Lock()
	if c.history.wake == nil {
		c.history.wake = make(chan struct{}, 1)
	}
	wake := c.history.wake
	c.history.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Wakes is the channel Wake signals; nil before the first Wake.
func (c *Component) Wakes() <-chan struct{} {
	c.history.mu.Lock()
	defer c.history.mu.Unlock()
	return c.history.wake
}

// Dirty says whether machine's conversation session changed since the sweep last read it.
func (c *Component) Dirty(machine, session string) bool { return c.dirty(searchKey{machine, session}) }

func (c *Component) dirty(k searchKey) bool {
	c.history.mu.Lock()
	defer c.history.mu.Unlock()
	return c.history.changes[k] != c.history.checked[k]
}

// Notifications are hints, never source records: an old event may cause a pull
// but cannot put an old generation back into the database.
func (c *Component) Signal(machine, event string, raw json.RawMessage) {
	keys := []searchKey{}
	switch event {
	case "session.items":
		var p struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(raw, &p) == nil && p.SessionID != "" {
			keys = append(keys, searchKey{machine, p.SessionID})
		}
	case "sessions.revs":
		var p struct {
			Revs map[string]int64 `json:"revs"`
		}
		if json.Unmarshal(raw, &p) == nil {
			for sid := range p.Revs {
				keys = append(keys, searchKey{machine, sid})
			}
		}
	default:
		return
	}
	expanded := make([]searchKey, 0, len(keys))
	for _, k := range keys {
		for _, alias := range c.host.PhysicalAliases(k.machine) {
			expanded = append(expanded, searchKey{alias, k.session})
		}
	}
	keys = expanded

	c.history.mu.Lock()
	if c.history.changes == nil {
		c.history.changes = map[searchKey]uint64{}
	}
	for _, k := range keys {
		c.history.changes[k]++
	}
	c.history.mu.Unlock()
	c.Wake()
	c.promptDeltaSync(keys)
}

// Sweep stores what changed of every listed assistant conversation on the machines that are online or reachable, and
// copies a few of the quiet ones a machine lists no more (sweepQuiet).
func (s *Component) Sweep(ctx context.Context, st PageStore) {
	if s.history.pressure.Holding(s.historyNow()) {
		return // durable reads keep timing out: the sweep's reads and writes wait (histguard.Pressure)
	}
	shadowed := s.host.Shadows(ctx)
	quiet := quietBudget{reads: quietReadsPerSweep, checks: quietChecksPerSweep}
	for _, machine := range s.host.DeviceList(ctx) {
		if !machine.Online && !machine.Reachable {
			continue
		}
		list, known := s.host.ListedSessions(ctx, machine.ID)
		if !known {
			continue
		}
		aliases := strings.Join(s.host.PhysicalAliases(machine.ID), "\x00")
		for _, c := range list {
			if ctx.Err() != nil {
				return
			}
			if !c.Assistant || c.PaneID != "" || c.IsDeleted() || shadowed(machine.ID, c.SessionID) {
				continue
			}
			s.sweepConversation(ctx, st, machine.ID, aliases, c)
		}
		s.sweepQuiet(ctx, st, machine.ID, aliases, list, &quiet)
	}
}

// sweepConversation is the sweep's look at machine's assistant conversation c (aliases: the machine's physical
// aliases, joined): it stores what changed of it unless the last authoritative look still holds. It says the machine
// the history is kept under when it asked the source ("" when it read nothing) and how that store ended.
func (s *Component) sweepConversation(ctx context.Context, st PageStore, machine, aliases string, c proto.Session) (string, error) {
	listed := searchKey{machine, c.SessionID}
	// Nothing to read or write since the last authoritative look: no logical lookup either (#22290).
	if s.historyLookHolds(listed, aliases, c) {
		return "", nil
	}
	source := machine
	root, lookupErr := s.host.LogicalConversation(ctx, source, c.SessionID)
	if errors.Is(lookupErr, db.ErrConversationDeleted) {
		s.historyNoteLook(listed, historyLook{aliases: aliases, deleted: true}, c)
		return "", nil
	}
	skip := lookupErr != nil || ctx.Value(histguard.LogicalHistoryOnlyKey{}) != nil && root == nil
	if !skip && root != nil {
		// Retired sources remain readable for frozen history, but their tails do
		// not revise the logical generation. Keep their original durable keys.
		matches := 0
		var matched logwire.Segment
		for _, seg := range root.Segments {
			if seg.SessionID == c.SessionID && s.host.SameMachine(seg.MachineID, source) {
				source = seg.MachineID
				matched = seg
				matches++
			}
		}
		skip = matches != 1
		if !skip && matched.State == "retired" && matched.FrozenEnd != nil && matched.SourceHistory != "" {
			if h, err := st.ConversationHistory(ctx, source, c.SessionID); err == nil && h != nil &&
				h.History == matched.SourceHistory && h.SummaryKnown &&
				logread.Covers(h.Coverage, 0, *matched.FrozenEnd) {
				return "", nil
			}
		}
	}
	if skip {
		// Nothing this look found can be kept (a failed read, no logical conversation where only those are
		// synchronized, a segment it cannot place): the next sweep looks again, as it always has.
		s.historyForgetLook(listed)
		return "", nil
	}
	s.historyNoteLook(listed, historyLook{aliases: aliases, source: source}, c)
	err := s.Sync(ctx, st, source, c)
	if IsConversationDeleted(err) {
		// Deleted for good (the ledger is never undone): the sweep looks again only when told of it, at a new
		// revision or when a probe falls due, and still finds it deleted before anything is written.
		s.historyNoteLook(listed, historyLook{aliases: aliases, deleted: true}, c)
		return source, err
	}
	// A concurrent switch can hold the logical row briefly. Observation keeps
	// its NOWAIT fence; contention is not a durable-history failure and needs
	// neither an error log nor a one-minute backoff before the normal sweep.
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return source, err
	}
	if err != nil && !errors.Is(err, db.ErrConversationHistoryChanged) && ctx.Err() == nil {
		k := searchKey{source, c.SessionID}
		now := s.historyNow()
		s.history.mu.Lock()
		if s.history.retry == nil {
			s.history.retry = map[searchKey]historyRetry{}
		}
		s.history.retry[k] = historyRetry{now.Add(time.Minute), c.Rev, s.history.changes[k]}
		s.history.mu.Unlock()
		if !errors.Is(err, ErrGenerationUnavailable) {
			s.host.Logf("assistant: synchronize durable conversation: %v", err)
		}
	}
	return source, err
}

// IsConversationDeleted says whether err is a deleted conversation's refusal, the database's or a node's.
func IsConversationDeleted(err error) bool {
	if errors.Is(err, db.ErrConversationDeleted) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "conversation_deleted"
}

// historyProbeEvery is how long c's stored history goes without its source being asked again.
func historyProbeEvery(c proto.Session) time.Duration {
	if c.Status == proto.StatusOffline {
		// Idle offline conversations whose durable history already covers the full
		// range at the current revision do not need a forced node probe every 30s;
		// still re-probe periodically so a same-revision rewrite is detected.
		return historyOfflineProbeInterval
	}
	return ProbeInterval
}

// historyState is what the book says of conversation k, listed as c, at now: the change events told of it, whether the
// next look must read its source (force: something told of it, a first look or a probe due), and whether historySync
// has nothing to read at all (idle: a retry wait, or found complete at this revision with nothing told of it since and
// no probe due).
func (s *Component) historyState(k searchKey, c proto.Session, now time.Time) (change uint64, force, idle bool) {
	s.history.mu.Lock()
	change = s.history.changes[k]
	dirty := change != s.history.checked[k]
	probedAt := s.history.probed[k]
	retry := s.history.retry[k]
	settled, wasSettled := s.history.settled[k]
	s.history.mu.Unlock()
	if retry.revision == c.Rev && retry.change == change && now.Before(retry.until) {
		return change, false, true
	}
	force = dirty || probedAt.IsZero() || now.Sub(probedAt) >= historyProbeEvery(c)
	// Found complete at this revision, nothing told of it since and no probe due: the reads would find it so again
	// (the switch, the deletion ledger, the stored history), so they wait for a change or the next probe.
	idle = !force && wasSettled && c.Rev > 0 && settled == (historySettled{revision: c.Rev, change: change})
	return change, force, idle
}

// historyNoteLook keeps what an authoritative look at listed conversation c found (historyLook). A deleted look is
// stamped with c's revision, the change events told of it and the time its probe falls due.
func (s *Component) historyNoteLook(listed searchKey, look historyLook, c proto.Session) {
	if look.deleted {
		look.revision, look.until = c.Rev, s.historyNow().Add(historyProbeEvery(c))
	}
	s.history.mu.Lock()
	defer s.history.mu.Unlock()
	if look.deleted {
		look.change = s.history.changes[listed]
	}
	if s.history.looks == nil {
		s.history.looks = map[searchKey]historyLook{}
	}
	s.history.looks[listed] = look
}

// historyForgetLook drops what the last look at listed conversation found, so the next sweep looks again.
func (c *Component) historyForgetLook(listed searchKey) {
	c.history.mu.Lock()
	delete(c.history.looks, listed)
	c.history.mu.Unlock()
}

// historyLookHolds reports whether the last authoritative look at listed conversation c, under the machine's physical
// aliases, still answers for it: deleted, with nothing told of it, the same revision and no probe due; or kept under a
// source whose history historySync would read nothing for (historyState's idle). The sweep then reads nothing for c.
func (s *Component) historyLookHolds(listed searchKey, aliases string, c proto.Session) bool {
	now := s.historyNow()
	s.history.mu.Lock()
	look, ok := s.history.looks[listed]
	change := s.history.changes[listed]
	s.history.mu.Unlock()
	if !ok || look.aliases != aliases {
		return false
	}
	if look.deleted {
		return look.revision == c.Rev && look.change == change && now.Before(look.until)
	}
	_, _, idle := s.historyState(searchKey{look.source, c.SessionID}, c, now)
	return idle
}

// Sync stores what is new of machine's conversation c from its source, in bounded pages.
func (s *Component) Sync(ctx context.Context, st PageStore, machine string, c proto.Session) error {
	k := searchKey{machine, c.SessionID}
	change, force, idle := s.historyState(k, c, s.historyNow())
	if idle {
		return nil
	}
	release, ok := s.history.persisting.TryAcquire(k)
	if !ok {
		return nil
	}
	defer release(s.Wake)
	for range 8 {
		if s.DB(ctx) == nil {
			return nil
		}
		if err := s.host.ConversationAvailable(ctx, machine, c.SessionID); err != nil {
			return err
		}
		h, err := st.ConversationHistory(ctx, machine, c.SessionID)
		if err != nil {
			return err
		}
		revision := c.Rev
		if !force && h != nil && revision > 0 && h.Revision == revision && h.TailSeq != nil && logread.Covers(h.Coverage, 0, *h.TailSeq) && h.SummaryKnown {
			s.history.mu.Lock()
			if s.history.settled == nil {
				s.history.settled = map[searchKey]historySettled{}
			}
			s.history.settled[k] = historySettled{revision: revision, change: change}
			s.history.mu.Unlock()
			s.maybePromptNavigationBackfill(st, machine, c.SessionID, h)
			if hook, ok := s.host.(interface {
				AfterHistorySync(context.Context, PageStore, string, proto.Session)
			}); ok {
				hook.AfterHistorySync(ctx, st, machine, c)
			}
			return nil
		}
		after := 0
		if h != nil {
			for _, r := range h.Coverage {
				if r.From == 0 {
					after = r.Through
					break
				}
			}
		}
		p := Params{SessionID: c.SessionID, After: &after, LazyImages: true}
		page, err := s.historyAfter(ctx, machine, c.SessionID, after)
		if err != nil {
			return err
		}
		if h != nil && page.History != "" && page.History != h.History && after != 0 {
			after = 0
			p.After = &after
			page, err = s.historyAfter(ctx, machine, c.SessionID, after)
			if err != nil {
				return err
			}
		}
		if err := s.Remember(ctx, st, machine, c.SessionID, h, p, page, revision); err != nil {
			return err
		}
		prevHistory := ""
		if h != nil {
			prevHistory = h.History
		}
		// Advance the logical tip only through the committed prefix; an uncommitted projection tail is not a
		// logical checkpoint.
		_, commitThrough, fullyCommitted := committedPersistPrefix(page.Items, page.CommittedToSeq, page.endSeq())
		logicalEnd := page.endSeq()
		if page.CommittedToSeq != nil {
			logicalEnd = max(after, commitThrough)
		}
		if err := s.host.ObserveLogical(ctx, machine, c.SessionID, prevHistory, page.History, logicalEnd, c.Rev); err != nil {
			return err
		}
		if hook, ok := s.host.(interface {
			AfterHistorySync(context.Context, PageStore, string, proto.Session)
		}); ok {
			hook.AfterHistorySync(ctx, st, machine, c)
		}
		if page.MoreAfter && page.endSeq() <= after {
			return errors.New("runtime history cursor did not advance")
		}
		if !page.MoreAfter {
			if page.CommittedToSeq != nil && !fullyCommitted {
				// The terminal source page still ends in live projections. Remember stored only the committed
				// prefix; keep the conversation dirty and wake another sync instead of marking it settled or
				// building the final summary/navigation checkpoint over unexported lines.
				s.Wake()
				return nil
			}
			fresh, err := st.ConversationHistory(ctx, machine, c.SessionID)
			if err != nil || fresh == nil {
				return err
			}
			s.maybePromptNavigationBackfill(st, machine, c.SessionID, fresh)
			needSummary := !fresh.SummaryKnown
			for _, it := range page.Items {
				needSummary = needSummary || it.Compact != nil
			}
			summaryFailed := false
			if needSummary {
				var handoff historyHandoffAnswer
				cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := s.Source(cctx, machine, assistantwire.DeviceAssistantHandoff, map[string]any{"session_id": c.SessionID}, &handoff)
				cancel()
				if err == nil {
					// The summary is read separately; fence a rewrite between the page and summary reads.
					cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					generation, verifyErr := s.Generation(cctx, machine, c.SessionID, intValue(fresh.TailSeq))
					cancel()
					if verifyErr != nil {
						return verifyErr
					}
					if generation != fresh.History {
						return db.ErrConversationHistoryChanged
					}
					if err := putHistorySummary(ctx, st, machine, c.SessionID, fresh.History, fresh.Revision, fresh.TailSeq, textfmt.ClipHandoffSummaryBytes(handoff.Summary, textfmt.HandoffSummaryMaxBytes)); err != nil {
						return err
					}
				} else {
					summaryFailed = true
				}
			}
			probedAt := s.historyNow()
			s.history.mu.Lock()
			if s.history.checked == nil {
				s.history.checked = map[searchKey]uint64{}
			}
			if s.history.probed == nil {
				s.history.probed = map[searchKey]time.Time{}
			}
			s.history.checked[k], s.history.probed[k] = change, probedAt
			if summaryFailed {
				if s.history.retry == nil {
					s.history.retry = map[searchKey]historyRetry{}
				}
				s.history.retry[k] = historyRetry{until: probedAt.Add(time.Minute), revision: c.Rev, change: change}
				delete(s.history.settled, k)
			} else {
				delete(s.history.retry, k)
			}
			s.history.mu.Unlock()
			return nil
		}
	}
	s.Wake() // more legacy pages remain; continue in the next bounded sweep
	return nil
}

// Routes serves durable history's statistics and its on-off setting.
func (c *Component) Routes() {
	c.host.Handle("GET /api/v1/assistant/history", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		st, ok := c.host.Store().(PageStore)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		stats, err := st.ConversationHistoryStats(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"enabled": c.DB(r.Context()) != nil, "stats": stats})
	})
	c.host.Handle("PUT /api/v1/assistant/history", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var p struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p); err != nil {
			reqbody.WriteErr(w, err, err)
			return
		}
		if p.Enabled == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if c.host.Store() == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := c.host.Store().PutSetting(r.Context(), SettingKey, p); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if *p.Enabled {
			c.history.mu.Lock()
			c.history.retry = nil
			c.history.probed = nil
			c.history.mu.Unlock()
		}
		c.Wake()
		apierr.WriteJSON(w, p)
	})
}
