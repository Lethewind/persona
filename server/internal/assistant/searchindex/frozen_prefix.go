package searchindex

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// A logical conversation's history token covers all its segments, so it moves whenever the live segment's source does:
// for Antigravity, about every turn. The segments before it are frozen, and one whose source, place and end are as they
// were has the rows already verified under the previous token. Verifying them again read tens of thousands of stored
// items each time and kept the manager busy for as long as anyone was talking. So the index remembers the frozen
// segments of the token each cursor stands on, and a new token is verified from the end of those that did not change.

// frozenSegment is what decides a frozen segment's rows and where they stand in the conversation.
type frozenSegment struct {
	id, machine, session, source string
	ordinal, offset, end         int
}

// frozenPrefix is the leading frozen segments of a conversation under one history token.
type frozenPrefix struct {
	history               string
	clearOrdinal, clearAt int
	segments              []frozenSegment
}

// frozenPrefixOf is conversation k's frozen prefix under history; false when the logical snapshot is not at that token
// (or k is no logical conversation).
func (c *Component) frozenPrefixOf(k searchKey, history string) (frozenPrefix, bool) {
	if c.search.owners == nil || history == "" {
		return frozenPrefix{}, false
	}
	lookup := c.search.owners()
	if lookup == nil {
		return frozenPrefix{}, false
	}
	row, err := lookup(k.machine, k.session)
	if err != nil || row == nil || row.Deleted || row.History != history {
		return frozenPrefix{}, false
	}
	p := frozenPrefix{history: history, clearOrdinal: row.ClearFloorOrdinal, clearAt: -1}
	if row.ClearFloorSeq != nil {
		p.clearAt = *row.ClearFloorSeq
	}
	for _, seg := range row.Segments {
		if seg.State != "active" && seg.State != "retired" || seg.Ordinal < row.ClearFloorOrdinal {
			continue // not in the conversation's history (logicalhistory.HistorySegments)
		}
		if seg.State != "retired" || seg.FrozenEnd == nil || seg.SourceHistory == "" && *seg.FrozenEnd > 0 {
			break
		}
		p.segments = append(p.segments, frozenSegment{id: seg.ID, machine: seg.MachineID, session: seg.SessionID,
			source: seg.SourceHistory, ordinal: seg.Ordinal, offset: seg.Offset, end: seg.Offset + *seg.FrozenEnd})
	}
	return p, true
}

// unchangedThrough is the last seq of the segments p and next both begin with, as far as they end by read; 0 when there
// is none.
func (p frozenPrefix) unchangedThrough(next frozenPrefix, read int) int {
	if p.clearOrdinal != next.clearOrdinal || p.clearAt != next.clearAt {
		return 0
	}
	through := 0
	for i, seg := range p.segments {
		if i >= len(next.segments) || seg != next.segments[i] || seg.end > read {
			break
		}
		through = seg.end
	}
	return through
}

// noteFrozenPrefix remembers the frozen segments of the token k's cursor stands on: its rows were verified, or read,
// under that token.
func (c *Component) noteFrozenPrefix(k searchKey, history string) {
	p, ok := c.frozenPrefixOf(k, history)
	if !ok || len(p.segments) == 0 {
		return // what is remembered of another token is not used for this one (verifyAfterFrozen)
	}
	c.search.mu.Lock()
	defer c.search.mu.Unlock()
	if c.search.frozen == nil {
		c.search.frozen = map[searchKey]frozenPrefix{}
	}
	c.search.frozen[k] = p
}

// prefixRowStore reads the one indexed row a verification past an unchanged prefix starts from.
type prefixRowStore interface {
	SearchLastRowThrough(ctx context.Context, staging bool, machine, session string, seq int) (db.SearchItemRow, bool, error)
}

var _ prefixRowStore = (*db.DB)(nil)

// verifyAfterFrozen is a verification of cur under newHistory that starts after the frozen segments both tokens share;
// nil when it has to start at the beginning, or state (nil for none yet) is already past them.
func (c *Component) verifyAfterFrozen(ctx context.Context, st indexStore, k searchKey, cur searchCursor, newHistory string, state *verifyState, staging bool) *verifyState {
	rows, ok := st.(prefixRowStore)
	if !ok {
		return nil
	}
	c.search.mu.Lock()
	known := c.search.frozen[k]
	c.search.mu.Unlock()
	if known.history == "" || known.history != cur.history {
		return nil
	}
	next, ok := c.frozenPrefixOf(k, newHistory)
	if !ok {
		return nil
	}
	through := known.unchangedThrough(next, cur.afterSeq)
	if through <= 0 {
		return nil // nothing in common that the index has read
	}
	if state != nil && state.srcAfter >= through {
		return nil
	}
	last, found, err := rows.SearchLastRowThrough(ctx, staging, k.machine, k.session, through)
	if err != nil || !found || last.PrefixHash == "" {
		return nil
	}
	state = newVerifyState(cur, newHistory)
	state.srcAfter = through
	state.storedAfterSeq, state.storedAfterID = last.Seq, last.ItemID
	state.chain, state.lastStoredSeq = last.PrefixHash, last.Seq
	// Every later row, stored or read, is past through: a divergence never has to undo this row.
	state.haveMatched, state.lastMatchedSeq, state.lastMatchedID = true, last.Seq, last.ItemID
	state.chainBeforeSeq = last.PrefixHash
	return state
}
