package logicalhistory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ReadConversation reads the authorized conversation's usual window or its persisted history.
// Put the search notice first in the budgeted header. Keep segment metadata separate from paging.
func (s *Component) ReadConversation(ctx context.Context, c proto.Session, turns int, includeSegments bool, segment, query string) (items []proto.Item, notice, segments string, err error) {
	if turns <= 0 {
		turns = 2
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	segment, query = strings.TrimSpace(segment), strings.TrimSpace(query)
	persisted := segment != "" || query != ""
	if !persisted {
		if err := s.host.Call(ctx, c.MachineID, assistantwire.DeviceSessionItems, map[string]any{"session_id": c.SessionID, "turns": min(turns, 10), "lazy_images": true}, &res); err != nil {
			return nil, "", "", err
		}
		if !includeSegments {
			return res.Items, "", "", nil
		}
	}
	var logical *db.LogicalConversation
	st, ok := s.host.Store().(ports.LogicalConversationStore)
	if ok {
		logical, err = s.host.LogicalConversation(ctx, st, c.MachineID, c.SessionID)
		if err != nil {
			return nil, "", "", err
		}
	}
	if persisted {
		res.Items, notice, err = s.persistedItems(ctx, st, c, logical, turns, segment, query)
		if err != nil || !includeSegments {
			return res.Items, notice, "", err
		}
	}
	metadata, err := segmentList(c, logical)
	if err != nil {
		return nil, "", "", err
	}
	return res.Items, notice, "\n\n" + string(metadata), nil
}

func segmentList(c proto.Session, logical *db.LogicalConversation) ([]byte, error) {
	type segment struct {
		Ordinal   int    `json:"ordinal"`
		State     string `json:"state"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Engine    string `json:"engine"`
		Launcher  string `json:"launcher,omitempty"`
		Model     string `json:"model,omitempty"`
	}
	var list struct {
		Epoch             int64     `json:"epoch,omitempty"`
		ClearFloorOrdinal int       `json:"clear_floor_ordinal,omitempty"`
		Segments          []segment `json:"segments"`
	}
	if logical == nil {
		list.Segments = []segment{{1, "active", c.MachineID, c.SessionID, proto.SessionEngineAgent(c), c.Launcher, c.Model}}
	} else {
		list.Epoch, list.ClearFloorOrdinal = logical.Epoch, logical.ClearFloorOrdinal
		list.Segments = make([]segment, len(logical.Segments))
		for i, seg := range logical.Segments {
			list.Segments[i] = segment{seg.Ordinal, seg.State, seg.MachineID, seg.SessionID, seg.Engine, seg.Launcher, seg.Model}
		}
		slices.SortFunc(list.Segments, func(a, b segment) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	}
	return json.Marshal(list)
}

func VisibleSegments(c *db.LogicalConversation) []logwire.Segment {
	out := make([]logwire.Segment, 0, len(c.Segments))
	for _, seg := range c.Segments {
		if seg.State == "active" || seg.State == "retired" {
			out = append(out, seg)
		}
	}
	return out
}

func logicalSegmentContext(ctx context.Context, seg logwire.Segment, strict bool) context.Context {
	if seg.FrozenEnd != nil {
		// Retired frozen segments cannot receive new sends or late native exports; keep durable history authoritative.
		ctx = context.WithValue(histguard.WithoutLiveRead(ctx), histguard.InlineViewSourceKey{}, nil)
		if !strict && seg.State == "retired" && seg.SourceHistory != "" {
			return histguard.WithFrozenSegment(ctx, seg.SourceHistory, *seg.FrozenEnd)
		}
	}
	return ctx
}

// HistorySegments excludes pre-clear segments before any transcript or navigation source is read.
func HistorySegments(c *db.LogicalConversation, includeBeforeClear bool) []logwire.Segment {
	segs := VisibleSegments(c)
	if c.ClearFloorOrdinal > 0 && !includeBeforeClear {
		segs = slices.DeleteFunc(segs, func(seg logwire.Segment) bool { return seg.Ordinal < c.ClearFloorOrdinal })
	}
	return segs
}

// equivalentSourceHistoryStore is the optional narrow hook a store may implement to record
// an equivalent transport-only source history token without rotating the logical
// conversation's history. Stores without it simply ignore the equivalent observation on
// the read path; the authoritative sweep still updates the literal token later.
type equivalentSourceHistoryStore interface {
	ObserveConversationSourceEquivalent(ctx context.Context, machine, session, history string) error
}

// ObserveReadSource records a newly discovered source history generation during a read path.
// Unchanged generations skip Postgres entirely to avoid needless transactions and NOWAIT locks;
// transient ErrConversationSwitchBusy contention during read-path metadata updates is treated
// as non-fatal because CheckRead enforces snapshot consistency at the end of the read.
// Equivalent transport-only suffix changes are recorded without rotating the conversation
// history, and a retired frozen segment's pinned generation is never rewritten by a live
// source observation.
func (c *Component) ObserveReadSource(ctx context.Context, st ports.LogicalConversationStore, seg logwire.Segment, history string) error {
	if history == "" {
		return c.host.Refusal(ctx, "missing_generation")
	}
	if seg.SourceHistory == history {
		return nil
	}
	if seg.FrozenEnd != nil && seg.State == "retired" && seg.SourceHistory != "" && db.EquivalentSourceHistory(seg.SourceHistory, history) {
		return nil
	}
	if db.EquivalentSourceHistory(seg.SourceHistory, history) {
		if narrow, ok := st.(equivalentSourceHistoryStore); ok {
			err := narrow.ObserveConversationSourceEquivalent(ctx, seg.MachineID, seg.SessionID, history)
			if errors.Is(err, db.ErrConversationSwitchBusy) {
				return nil
			}
			return err
		}
		return nil
	}
	err := st.ObserveConversationSource(ctx, seg.MachineID, seg.SessionID, history)
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return nil
	}
	return err
}

// ReadHandoffSource reads a runtime summary and local transcript reference together.
// A fresh session or a cached summary only needs the reference, which never crosses machines.
func (c *Component) ReadHandoffSource(ctx context.Context, source logwire.Segment, target string, referenceOnly bool, out any) error {
	local := source.MachineID != "" && source.MachineID == target
	if referenceOnly && !local {
		return nil
	}
	params := map[string]any{"session_id": source.SessionID}
	if referenceOnly {
		params["reference_only"] = true
	} else if local {
		params["include_reference"] = true
	}
	return c.PhysicalCall(histguard.WithLiveRead(ctx), source.MachineID, assistantwire.DeviceAssistantHandoff, params, out)
}

func (c *Component) PhysicalCall(ctx context.Context, machine, method string, p any, out any) error {
	ctx = context.WithValue(ctx, histguard.LogicalSourceKey{}, true)
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, handled, err := c.host.HistoryAnswer(ctx, machine, method, raw)
	if !handled {
		data, err = c.host.ReadPhysical(ctx, machine, method, p)
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (s *Component) Call(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case proto.MethodSessionInputPreviews:
		return s.inputPreviews(ctx, st, c, raw)
	case proto.MethodSessionItemsWindow:
		return s.itemsWindow(ctx, st, c, raw)
	}
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if method == "session.item" || method == "session.image" {
		return s.FullItem(ctx, c, method, p)
	}
	if method == assistantwire.DeviceAssistantHandoff {
		p.Turns, p.LazyImages = 6, true
		if p.SkipBackground {
			p.Turns = 10 // the page's most: the background rounds left out make room for the owner's
		}
		page, err := s.HandoffPage(ctx, st, c, p)
		if err != nil {
			return nil, err
		}
		partial, summary := page.Partial, ""
		var recent []prompts.HandoffTurn
		if hs, ok := s.host.Store().(durablehistory.PageStore); ok {
			segs := HistorySegments(c, false)
			for i := len(segs) - 1; i >= 0; i-- {
				seg := segs[i]
				source, e := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
				if e != nil {
					return nil, e
				}
				if source != nil && source.SummaryKnown {
					summary = source.Summary
					break
				}
			}
		}
		var rounds prompts.BackgroundRounds
		for _, it := range page.Items {
			background := rounds.In(it)
			if it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
				continue
			}
			if it.Stored != nil && !it.Stored.Complete {
				partial = true
				continue
			}
			if p.SkipBackground && background {
				continue
			}
			text := strings.TrimSpace(transcript.StripInjected(it.Text))
			if text == "" {
				continue
			}
			recent = append(recent, prompts.HandoffTurn{Role: it.Role, Text: textfmt.Clip(text, 800)})
		}
		return s.host.Handoff(summary, recent, partial)
	}
	if p.UserInputs {
		return s.logicalUserInputs(ctx, st, c, p)
	}
	page, err := s.Page(ctx, st, c, p)
	if err != nil {
		return nil, err
	}
	return json.Marshal(page)
}

func (s *Component) FullItem(ctx context.Context, c *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error) {
	segs := VisibleSegments(c)
	if len(segs) == 0 {
		return nil, s.host.Refusal(ctx, "unavailable")
	}
	seg, source := segs[0], p.ItemID
	if id, item, ok := proto.ParseSegmentItemID(p.ItemID); ok {
		i := slices.IndexFunc(segs, func(candidate logwire.Segment) bool { return candidate.Ordinal > 1 && candidate.ID == id })
		if i < 0 {
			return nil, s.host.Refusal(ctx, "private_segment")
		}
		seg, source = segs[i], item
	}
	st, ok := s.host.Store().(ports.LogicalConversationStore)
	if !ok {
		return nil, s.host.Refusal(ctx, "unavailable")
	}
	segCtx := logicalSegmentContext(ctx, seg, p.Strict)
	check := func() error {
		var tail durablehistory.Page
		if err := s.PhysicalCall(segCtx, seg.MachineID, assistantwire.DeviceSessionItems, map[string]any{"session_id": seg.SessionID, "limit": 1, "lazy_images": true, "strict_read": p.Strict}, &tail); err != nil {
			return err
		}
		if err := s.ObserveReadSource(ctx, st, seg, tail.History); err != nil {
			return err
		}
		return s.CheckRead(ctx, st, c)
	}
	if err := check(); err != nil {
		return nil, err
	}
	params := map[string]any{"session_id": seg.SessionID, "item_id": source, "strict_read": p.Strict}
	// Fetch the item first even for images: prove it is inside the frozen public
	// range before fetching or returning its bytes through a scoped logical link.
	var it proto.Item
	if err := s.PhysicalCall(segCtx, seg.MachineID, "session.item", params, &it); err != nil {
		return nil, err
	}
	projected, ok, err := logread.Project(seg, it, c.MachineID, c.SessionID, c.History)
	if err != nil {
		return nil, err
	}
	if !ok || projected.ID != p.ItemID {
		return nil, s.host.Refusal(ctx, "private_segment")
	}
	projected.RetiredSegment = projected.RetiredSegment || seg.State == "retired"
	if method == "session.image" {
		var image proto.Image
		params["preview"] = p.Preview
		if err := s.PhysicalCall(segCtx, seg.MachineID, method, params, &image); err != nil {
			return nil, err
		}
		if err := check(); err != nil {
			return nil, err
		}
		return json.Marshal(image)
	}
	if err := check(); err != nil {
		return nil, err
	}
	return json.Marshal(projected)
}

func logicalPageLimit(p durablehistory.Params) int {
	return histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
}

func mergeLogicalSpan(coverage []logwire.Range, end int, seg logwire.Segment, from, to int) ([]logwire.Range, int, error) {
	a, b, err := logread.Span(seg, from, to)
	if err != nil {
		return coverage, end, err
	}
	return logread.MergeRanges(coverage, logwire.Range{From: a, Through: b}), max(end, b), nil
}

// Physical line intervals, not normalized-item counts, compose the public cursor.
// A second read of the root detects activation or source rewrites during a page.
func (s *Component) Page(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	return s.page(ctx, st, c, p, false)
}

// HandoffPage cleans user turns by source segment before recent excerpts or summaries are clipped.
func (s *Component) HandoffPage(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	return s.page(ctx, st, c, p, true)
}

// backgroundPendingIDs resolves the O(1) active-card set for a background fold from the root-injected fleet
// enumeration. A nil injection leaves the fold with transcript-intrinsic boundaries only.
func (s *Component) backgroundPendingIDs(machine, sid string) []string {
	if s.pendingInteractions == nil {
		return nil
	}
	return transcript.PendingToolUseIDsFromInteractions(s.pendingInteractions(machine, sid))
}

// backgroundOpenPlanIDs resolves the open plan-id set for a background fold from the root-injected plan reader.
func (s *Component) backgroundOpenPlanIDs(ctx context.Context, machine, sid string) []string {
	if s.openPlanIDs == nil {
		return nil
	}
	return s.openPlanIDs(ctx, machine, sid)
}

func (s *Component) page(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, p durablehistory.Params, handoff bool) (durablehistory.Page, error) {
	timeline := p.TimelineMeta || p.FoldClasses != ""
	if timeline {
		// Negotiated metadata and selected compression use the same additive authoritative union as durable history;
		// a caller-supplied partial list cannot hide another live card.
		p.PendingToolUseIDs = append(p.PendingToolUseIDs, s.backgroundPendingIDs(c.MachineID, c.SessionID)...)
	} else if p.FoldBackground && len(p.PendingToolUseIDs) == 0 {
		// O(1) live-card boundary from the manager fleet; absent injection keeps transcript-intrinsic boundaries.
		p.PendingToolUseIDs = s.backgroundPendingIDs(c.MachineID, c.SessionID)
	}
	if p.FoldBackground || timeline {
		// Union the authoritative open-plan set so a caller-supplied list cannot hide a real awaiting plan; the fold
		// deduplicates ids.
		p.ActivePlanIDs = append(p.ActivePlanIDs, s.backgroundOpenPlanIDs(ctx, c.MachineID, c.SessionID)...)
	}
	page := durablehistory.Page{History: c.History, Items: []proto.Item{}, ClearFloorSeq: c.ClearFloorSeq}
	segs := HistorySegments(c, p.IncludeBeforeClear)
	floor := 0
	if c.ClearFloorSeq != nil && !p.IncludeBeforeClear {
		floor = *c.ClearFloorSeq
		if p.After != nil {
			after := max(*p.After, floor)
			p.After = &after
		}
	}
	forward := p.After != nil || p.Through != nil
	if !forward {
		for i, j := 0, len(segs)-1; i < j; i, j = i+1, j-1 {
			segs[i], segs[j] = segs[j], segs[i]
		}
	}
	limit := logicalPageLimit(p)
	if (p.FoldBackground || p.FoldClasses != "") && p.Turns > 0 && p.After == nil && p.Through == nil {
		// Background compression spends one slot per round, so the cross-segment raw budget matches the shared
		// bounded scan cap instead of the 2000-row output limit.
		limit = transcript.BackgroundRawScanLimit
	}
	var coverage []logwire.Range
	end := floor
	moreSource, moreOlder := false, false
	strictQueried := 0
	allStrict := p.Strict
	var committedToSeq *int
	coveragePartial := false
	payloadIncomplete := false
	for index, seg := range segs {
		if p.Before != nil && *p.Before > 0 && seg.Offset >= *p.Before {
			continue
		}
		if p.Through != nil && seg.Offset >= *p.Through {
			continue
		}
		if p.Through != nil && seg.FrozenEnd != nil && seg.Offset+*seg.FrozenEnd < max(1, intValue(p.From)) {
			continue
		}
		if p.After != nil && seg.FrozenEnd != nil && seg.Offset+*seg.FrozenEnd <= *p.After {
			continue
		}
		if seg.FrozenEnd != nil && *seg.FrozenEnd == 0 {
			var err error
			coverage, end, err = mergeLogicalSpan(coverage, end, seg, 0, 0)
			if err != nil {
				return page, err
			}
			continue
		}
		params := map[string]any{"session_id": seg.SessionID, "limit": limit, "lazy_images": p.LazyImages, "strict_read": p.Strict}
		if p.After != nil {
			params["after_seq"] = max(0, *p.After-seg.Offset)
		}
		if p.Through != nil {
			params["from_seq"] = max(1, intValue(p.From)-seg.Offset)
			params["through_seq"] = max(0, *p.Through-seg.Offset)
		}
		if p.Before != nil && *p.Before > 0 {
			params["before_seq"] = max(1, *p.Before-seg.Offset)
		}
		if seg.FrozenEnd != nil {
			if forward {
				params["from_seq"] = max(1, intValue(p.After)+1-seg.Offset)
				if p.Through != nil {
					params["from_seq"] = max(1, intValue(p.From)-seg.Offset)
				}
				params["through_seq"] = *seg.FrozenEnd
				if p.Through != nil {
					params["through_seq"] = min(*seg.FrozenEnd, max(0, *p.Through-seg.Offset))
				}
				delete(params, "after_seq")
			} else {
				before := *seg.FrozenEnd + 1
				if v, ok := params["before_seq"].(int); ok {
					before = min(before, v)
				}
				params["before_seq"] = before
			}
		}
		if p.Turns > 0 && !forward {
			params["turns"] = min(p.Turns, 10)
			if p.FoldBackground || p.FoldClasses != "" {
				// Cross-segment background folding needs the wider raw scan at each physical source; the fold
				// itself is built only after segments are combined below.
				params["turn_raw_limit"] = transcript.BackgroundRawScanLimit
			}
		}
		agyHandoff := handoff && (proto.AssistantEngineKind(seg.Engine) == "agy" || seg.Engine == "antigravity")
		segCtx := logicalSegmentContext(ctx, seg, p.Strict)
		stopSegments := false
		var pager histguard.BackwardPager
		for inner := 0; inner < histguard.MaxSegmentBackwardPages; inner++ {
			reqBefore, _ := params["before_seq"].(int)
			segMeta := &historyPageMeta{}
			innerCtx := withHistoryPageMeta(segCtx, segMeta)
			var source durablehistory.Page
			if err := s.PhysicalCall(innerCtx, seg.MachineID, assistantwire.DeviceSessionItems, params, &source); err != nil {
				if s.host.MissingTranscript(err) && s.host.UnwrittenSegmentReadable(ctx, c, seg) {
					var spanErr error
					coverage, end, spanErr = mergeLogicalSpan(coverage, end, seg, 0, 0)
					if spanErr != nil {
						return page, spanErr
					}
					break
				}
				return page, err
			}
			// A raw range can omit its generation. In a frozen segment, a newer source can supply a verified
			// continuation so a cursor from a detached window can still page forward through that segment.
			if source.History == "" && p.After != nil && seg.FrozenEnd != nil {
				from := max(1, *p.After+1-seg.Offset)
				through := from + min(*seg.FrozenEnd-from, 2*proto.MaxWindowRadius)
				scoped := proto.ItemsWindowRequest{SessionID: proto.NavigationSessionID(seg.SessionID), FromSeq: from, ThroughSeq: through, BeforeSeq: *seg.FrozenEnd + 1}
				var window proto.ItemsWindow
				if err := s.PhysicalCall(innerCtx, seg.MachineID, proto.MethodSessionItemsWindow, scoped, &window); err == nil && window.Matches(scoped) {
					source = durablehistory.Page{Items: window.Items, History: window.History, FromSeq: &window.FromSeq, ToSeq: &window.ToSeq, MoreAfter: window.MoreAfter}
				}
			}
			if source.History == "" {
				if len(source.Items) == 0 && intValue(source.ToSeq) == 0 && s.host.UnwrittenSegmentReadable(ctx, c, seg) {
					var spanErr error
					coverage, end, spanErr = mergeLogicalSpan(coverage, end, seg, 0, 0)
					if spanErr != nil {
						return page, spanErr
					}
					break
				}
				return page, s.host.Refusal(ctx, "missing_generation")
			}
			if source.Partial {
				// Never let a degraded durable fallback overwrite a segment's observed source
				// generation or project items from a mismatched/stale generation.
				if seg.SourceHistory != "" && source.History != seg.SourceHistory {
					return page, s.host.Refusal(ctx, "unavailable")
				}
			} else if err := s.ObserveReadSource(ctx, st, seg, source.History); err != nil {
				return page, err
			}
			strictQueried++
			allStrict = allStrict && source.StrictRead
			// A fold must be built after combining segments, never imported as source data.
			prevItems := len(page.Items)
			for _, it := range source.Items {
				if !forward && inner > 0 && reqBefore > 0 && it.Seq >= reqBefore {
					continue
				}
				projected, ok, err := logread.Project(seg, it, c.MachineID, c.SessionID, c.History)
				if err != nil {
					return page, err
				}
				if !ok {
					continue
				}
				if p.After != nil && projected.Seq <= *p.After || p.Before != nil && *p.Before > 0 && projected.Seq >= *p.Before || p.Through != nil && (projected.Seq < intValue(p.From) || projected.Seq > *p.Through) {
					continue
				}
				if seg.State == "retired" {
					projected.RetiredSegment = true
				}
				if agyHandoff && projected.Kind == proto.KindText && projected.Role == "user" {
					projected.Text = compat.CleanAgyHandoffUserText(projected.Text)
				}
				page.Items = append(page.Items, projected)
			}
			sourceHasMore := source.HasMore != nil && *source.HasMore
			from, to := intValue(source.FromSeq), intValue(source.ToSeq)
			if source.ToSeq == nil {
				for _, it := range source.Items {
					to = max(to, it.Seq)
				}
			}
			if !forward && source.FromSeq == nil && (source.HasMore == nil || *source.HasMore) {
				if len(source.Items) > 0 {
					from = max(0, source.Items[0].Seq-1)
				} else if sourceHasMore {
					from = to
				}
			}
			if !forward {
				to = histguard.NormalizeBackwardToSeq(to, reqBefore, source.ToSeq == nil, inner > 0 || seg.FrozenEnd != nil)
			}
			var err error
			coverage, end, err = mergeLogicalSpan(coverage, end, seg, from, to)
			if err != nil {
				return page, err
			}
			if c := histguard.TailCommitted(forward, p.Through != nil || p.Before != nil && *p.Before > 0, forward && index+1 == len(segs) || !forward && index == 0,
				seg.FrozenEnd != nil, inner, seg.Offset, source.CommittedToSeq); c != nil {
				committedToSeq = c
			}
			if seg.FrozenEnd != nil {
				segEnd := seg.Offset + *seg.FrozenEnd
				if p.Through != nil {
					segEnd = min(segEnd, *p.Through)
				}
				end = max(end, segEnd)
			}
			page.Partial = page.Partial || source.Partial
			page.Fallback = page.Fallback || source.Fallback
			coveragePartial = coveragePartial || source.Fallback || (source.Partial && (!segMeta.observed || segMeta.coveragePartial))
			payloadIncomplete = payloadIncomplete || (segMeta.observed && segMeta.payloadIncomplete)
			moreSource = moreSource || source.MoreAfter || source.More
			if forward {
				if (p.After != nil || p.Through != nil) && seg.FrozenEnd != nil && (source.MoreAfter || source.More) {
					stopSegments = true
					break // finish this segment before advancing to its successor
				}
				if len(page.Items) >= limit && p.Turns <= 0 {
					moreSource = moreSource || index+1 < len(segs)
					stopSegments = true
				}
				break
			}
			nextBefore, continueInner, segMoreOlder, stop := pager.Step(
				page.Items, page.Items[prevItems:], limit, p.Turns,
				inner, reqBefore, source.Items, sourceHasMore, from, index+1 < len(segs),
			)
			moreOlder = moreOlder || segMoreOlder
			if continueInner {
				params["before_seq"] = nextBefore
				continue
			}
			stopSegments = stop
			break
		}
		if stopSegments {
			break
		}
	}
	sort.SliceStable(page.Items, func(i, j int) bool { return page.Items[i].Seq < page.Items[j].Seq })
	trimmedFront := false
	if len(page.Items) > limit {
		if forward {
			last := limit
			for last < len(page.Items) && page.Items[last].Seq == page.Items[last-1].Seq {
				last++
			}
			page.Items = page.Items[:last]
		} else {
			first := len(page.Items) - limit
			for first > 0 && page.Items[first].Seq == page.Items[first-1].Seq {
				first--
			}
			trimmedFront = first > 0
			page.Items = page.Items[first:]
		}
	}
	if p.Turns > 0 && !forward {
		first := turnStart(page.Items, p.Turns)
		if first > 0 {
			trimmedFront = true
		}
		page.Items = page.Items[first:]
	}
	from, to := floor, end
	if len(coverage) > 0 {
		from = coverage[0].From
		to = coverage[len(coverage)-1].Through
	}
	if p.After != nil {
		from = max(from, *p.After)
	}
	if p.Through != nil {
		from = max(from, intValue(p.From)-1)
		to = min(to, *p.Through)
	}
	if p.Before != nil && *p.Before > 0 {
		to = min(to, *p.Before-1)
	}
	if forward && len(page.Items) > 0 && len(page.Items) >= limit {
		to = min(to, page.Items[len(page.Items)-1].Seq)
	}
	if trimmedFront && len(page.Items) > 0 {
		from = max(from, page.Items[0].Seq-1)
	}
	if to < from {
		to = from
	}
	page.ToSeq = &to
	if forward || p.Strict || c.ClearFloorSeq != nil {
		page.FromSeq = &from
	}
	if p.Strict && strictQueried > 0 && allStrict {
		page.StrictRead = true
	}
	if committedToSeq != nil && *committedToSeq < to {
		page.CommittedToSeq = committedToSeq
	}
	logicalCoverageGap := !logread.Covers(coverage, from, to)
	page.Partial = page.Partial || logicalCoverageGap
	coveragePartial = coveragePartial || logicalCoverageGap
	if forward {
		page.MoreAfter = moreSource || to < end
	} else {
		more := from > floor || moreOlder
		page.HasMore = &more
	}
	if p.Through != nil {
		page.More = page.MoreAfter
		page.MoreAfter = false
	}
	page = durablehistory.FinalizePage(page, p)
	if err := s.CheckRead(ctx, st, c); err != nil {
		return page, err
	}
	histguard.RecordPageMeta(ctx, coveragePartial || page.Fallback, payloadIncomplete)
	return page, nil
}

func (s *Component) CheckRead(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation) error {
	latest, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return err
	}
	if latest == nil || latest.Deleted {
		return db.ErrConversationDeleted
	}
	// Preparing a switch freezes the active source before activation moves epoch or history.
	if latest.Epoch != c.Epoch || latest.History != c.History ||
		!slices.EqualFunc(VisibleSegments(c), VisibleSegments(latest), func(a, b logwire.Segment) bool {
			return a.ID == b.ID && a.Offset == b.Offset && (a.FrozenEnd == nil) == (b.FrozenEnd == nil) &&
				intValue(a.FrozenEnd) == intValue(b.FrozenEnd)
		}) {
		s.host.LogicalChanged()
		return db.ErrConversationHistoryChanged
	}
	return nil
}

// segmentStarredItemIDs projects public stars onto one physical history. The first
// segment accepts both legacy bare IDs and stars explicitly scoped to that segment.
func segmentStarredItemIDs(seg logwire.Segment, starred []string) []string {
	var out []string
	for _, id := range starred {
		if seg.Ordinal > 1 {
			if source, ok := seg.SourceItemID(id); ok {
				out = append(out, source)
			}
			continue
		}
		segment, source, scoped := proto.ParseSegmentItemID(id)
		if !scoped {
			out = append(out, id)
		} else if segment == seg.ID {
			out = append(out, source)
		}
	}
	return out
}

func (s *Component) logicalUserInputs(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, p durablehistory.Params) (json.RawMessage, error) {
	out := proto.UserInputIndex{History: c.History, Inputs: []proto.UserInputPosition{}, ClearFloorSeq: c.ClearFloorSeq}
	for _, seg := range HistorySegments(c, p.IncludeBeforeClear) {
		if seg.FrozenEnd != nil && *seg.FrozenEnd == 0 {
			continue
		}
		params := map[string]any{"session_id": seg.SessionID, "user_inputs": true}
		if p.MetaOnly {
			params["meta_only"] = true
		}
		if p.Highlights {
			params["highlights"] = true
			if len(p.PendingToolUseIDs) > 0 {
				params["pending_tool_use_ids"] = p.PendingToolUseIDs
			}
			if segStars := segmentStarredItemIDs(seg, p.StarredItemIDs); len(segStars) > 0 {
				params["starred_item_ids"] = segStars
			}
		}
		if seg.FrozenEnd != nil {
			// Scope excerpts as well as positions. The final visible input can have a reply in the private tail.
			params["before_seq"] = *seg.FrozenEnd + 1
		}
		segCtx := ctx
		if seg.FrozenEnd != nil {
			segCtx = histguard.WithoutLiveRead(ctx)
		}
		var source proto.UserInputIndex
		err := s.PhysicalCall(segCtx, seg.MachineID, assistantwire.DeviceSessionItems, params, &source)
		if err != nil && seg.FrozenEnd != nil && s.host.MissingTranscript(err) {
			// The retired segment's transcript is gone: its stored rows are the only copy, cut bodies included.
			err = s.PhysicalCall(db.WithTruncatedNavigation(segCtx), seg.MachineID, assistantwire.DeviceSessionItems, params, &source)
		}
		if err != nil {
			if s.host.MissingTranscript(err) && s.host.UnwrittenSegmentReadable(ctx, c, seg) {
				continue
			}
			return nil, err
		}
		if source.Total != len(source.Inputs) || source.Inputs == nil {
			return nil, errors.New("incomplete source input positions")
		}
		if source.History != "" {
			if err := s.ObserveReadSource(ctx, st, seg, source.History); err != nil {
				return nil, err
			}
		}
		for _, it := range source.Inputs {
			// Older nodes ignore the boundary and send positions alone.
			if seg.FrozenEnd != nil && it.Seq > *seg.FrozenEnd {
				continue
			}
			if p.MetaOnly {
				it = it.WithoutExcerpts()
			}
			seq, err := logread.Seq(seg, it.Seq)
			if err != nil {
				return nil, err
			}
			it.ID, it.Seq = seg.ItemID(it.ID), seq
			out.Inputs = append(out.Inputs, it)
		}
	}
	if err := s.CheckRead(ctx, st, c); err != nil {
		return nil, err
	}
	out.Total = len(out.Inputs)
	return json.Marshal(out)
}

// Execution controls may only refer to the active physical source. A retired
// reference must never select an unrelated same-ID item in the new engine.
func ActiveItemID(active logwire.Segment, ref string) (string, error) {
	if id, source, ok := proto.ParseSegmentItemID(ref); ok {
		if active.Ordinal > 1 && active.ID == id {
			return source, nil
		}
		return "", db.ErrConversationEpoch
	}
	if active.Ordinal == 1 {
		return ref, nil
	}
	return "", db.ErrConversationEpoch
}
