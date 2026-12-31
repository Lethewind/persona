package logicalhistory

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/chatsearch"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ReadLink keeps ordinary reads web-only. Search results also link to messages on hubs without a public URL.
func (s *Component) ReadLink(ctx context.Context, session, query string) string {
	path := deeplink.Conversation(session)
	link := deeplink.Web(s.host.WebBase(ctx), path)
	if link == "" && strings.TrimSpace(query) != "" {
		return deeplink.App(path)
	}
	return link
}

func turnStart(items []proto.Item, turns int) int {
	first, seen := len(items), 0
	for first > 0 && seen < min(turns, 10) {
		first--
		if transcript.IsPagePrompt(items[first]) {
			seen++
		}
	}
	for first > 0 && items[first].Seq == items[first-1].Seq {
		first--
	}
	return first
}

const (
	maxSearchMatches = 20
	maxSearchRows    = 10000
)

// persistedItems only follows sources from the authorized root. A selector is never a lookup key on its own.
func (s *Component) persistedItems(ctx context.Context, st ports.LogicalConversationStore, c proto.Session, logical *db.LogicalConversation, turns int, selector, query string) ([]proto.Item, string, error) {
	store, ok := s.host.Store().(durablehistory.PageStore)
	if !ok || st == nil {
		return nil, "", errors.New("persisted conversation history is unavailable")
	}
	registered := logical != nil
	if !registered {
		// The same single source that include_segments reports before the first switch.
		logical = &db.LogicalConversation{MachineID: c.MachineID, SessionID: c.SessionID, Segments: []logwire.Segment{
			{Ordinal: 1, State: "active", MachineID: c.MachineID, SessionID: c.SessionID},
		}}
	} else if logical.Deleted {
		return nil, "", db.ErrConversationDeleted
	} else if logical.SessionID != c.SessionID || logical.MachineID != c.MachineID && !s.devices.PhysicalSameMachine(logical.MachineID, c.MachineID) {
		// LogicalConversation also resolves private segments. Only the public root was authorized.
		return nil, "", s.host.Refusal(ctx, "private_segment")
	}
	segs := HistorySegments(logical, false)
	if selector != "" {
		i := slices.IndexFunc(segs, func(seg logwire.Segment) bool {
			return selector == strconv.Itoa(seg.Ordinal) || selector == seg.SessionID
		})
		if i < 0 {
			return nil, "", errors.New("segment must be a visible ordinal or session_id of this conversation")
		}
		segs = segs[i : i+1]
	}
	if chatsearch.QueryPrefix(query) != query {
		return nil, "", errors.New("query exceeds the chat search length limit")
	}
	words := searchtext.Words(query)
	var notice string
	var items []proto.Item
	// Search newest first, sharing the scan and result limits across all sources.
	remaining := maxSearchRows
	for index, seg := range slices.Backward(segs) {
		if remaining <= 0 || len(items) == maxSearchMatches {
			break
		}
		h, err := store.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
		if err != nil {
			return nil, "", err
		}
		if h == nil {
			continue
		}
		if seg.SourceHistory != "" && !db.EquivalentSourceHistory(seg.SourceHistory, h.History) {
			return nil, "", db.ErrConversationHistoryChanged
		}
		// Source rows are one-based. The store reads (after, through], including the last frozen line.
		after := max(0, intValue(h.ClearFloorSeq), intValue(logical.ClearFloorSeq)-seg.Offset)
		through := logread.MaxLogicalSeq - seg.Offset
		if seg.FrozenEnd != nil {
			through = *seg.FrozenEnd
		} else if seg.State == "retired" {
			return nil, "", db.ErrConversationHistoryChanged
		}
		limit := histguard.LogicalPageLimit(false, false, turns, 0)
		var partial []proto.Item
		for through > after && remaining > 0 && len(items) < maxSearchMatches {
			page, next, scanned, err := storedPage(ctx, store, logical, seg, h.History, after, through, min(remaining, limit))
			if err != nil {
				return nil, "", err
			}
			// The borrow envelope can be on either side of a page boundary. Hold the
			// oldest unfinished turn for the next page and omit it if the scan stops.
			page = append(page, partial...)
			partial = nil
			if next > after {
				i := 0
				for i < len(page) && !spaceborrow.OwnerInput(page[i]) {
					i++
				}
				partial, page = page[:i], page[i:]
			}
			page = spaceborrow.Without(logical.SessionID, page)
			if query == "" {
				items = page[turnStart(page, turns):]
				break
			}
			var more bool
			items, more = appendMatches(items, page, words, seg.Ordinal)
			remaining -= scanned
			through = next
			// Reaching a cap on the last row of the oldest source is still a complete search.
			if more || through > after || index > 0 {
				switch {
				case len(items) == maxSearchMatches:
					notice = fmt.Sprintf("[Partial search, %d matches max] ", maxSearchMatches)
				case remaining <= 0:
					notice = fmt.Sprintf("[Partial search, %d rows max] ", maxSearchRows)
				}
			}
		}
	}
	if registered {
		if err := s.CheckRead(ctx, st, logical); err != nil {
			return nil, "", err
		}
	} else if latest, err := s.host.LogicalConversation(ctx, st, c.MachineID, c.SessionID); err != nil {
		return nil, "", err
	} else if latest != nil {
		return nil, "", db.ErrConversationHistoryChanged
	}
	if query != "" {
		slices.Reverse(items)
	}
	return items, notice, nil
}

func storedPage(ctx context.Context, store durablehistory.PageStore, logical *db.LogicalConversation, seg logwire.Segment, history string, after, through, limit int) ([]proto.Item, int, int, error) {
	rows, err := store.ConversationItems(logread.WithHistoryPageSource(ctx, logread.HistoryPageSourceConversationRead()), seg.MachineID, seg.SessionID, history, after, through, limit, true)
	if err != nil {
		return nil, 0, 0, err
	}
	page := make([]proto.Item, 0, len(rows))
	for _, row := range rows {
		it, visible, err := logread.Project(seg, row.Item, logical.MachineID, logical.SessionID, logical.History)
		if err != nil {
			return nil, 0, 0, err
		}
		if visible && row.Item.Seq > after {
			page = append(page, it)
		}
	}
	next := 0
	if len(rows) >= limit {
		next = rows[0].Item.Seq - 1
	}
	return page, next, len(rows), nil
}

// appendMatches reports whether the match limit left part of this page unexamined.
func appendMatches(items, page []proto.Item, words []string, ordinal int) ([]proto.Item, bool) {
	for i, it := range slices.Backward(page) {
		body, ok := searchtext.IndexText(it)
		if !ok || !searchtext.Matches(body, words) {
			continue
		}
		excerpt, _ := searchtext.Snippet(body, words)
		it.Text = fmt.Sprintf("seq=%d ordinal=%d %s %s %s", it.Seq, ordinal, it.Role, it.TS.Format(time.RFC3339), excerpt)
		items = append(items, it)
		if len(items) == maxSearchMatches {
			return items, i > 0
		}
	}
	return items, false
}
