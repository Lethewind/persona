package tray

import (
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Round holds the session and interaction index shared across every conversation sorted in one live round.
type Round struct {
	book     *book
	analysis *Analysis
}

// NewRound prepares a reusable round sorter over sessions, interactions, and analysis at now.
func NewRound(sessions []*proto.Session, interactions []proto.Interaction, now time.Time, sideFold bool, analysis *Analysis) *Round {
	b := newBook(sessions, interactions, now, sideFold)
	b.trackUpdatedAt = true
	return &Round{book: b, analysis: analysis}
}

// Sort sorts one conversation's tray using this round's shared session book and to-do analysis.
func (r *Round) Sort(in assistantwire.TrayInput, loc *time.Location) assistantwire.ConversationTrayEntries {
	return r.book.sortWithAnalysis(in, loc, r.analysis)
}

type zoneDeadline struct {
	todo *todo
	at   int64
}

// RoundStamp summarizes the non-to-do inputs and next time-dependent boundary of a completed round so callers
// can skip re-sorting unchanged rounds for the same to-do list and analysis. It is immutable once built.
type RoundStamp struct {
	at                 int64
	validUntil         int64 // Unix milliseconds; 0 means no pending time deadline
	zoneDeadlines      []zoneDeadline
	digest             [32]byte
	updatedAtSensitive map[agentKey]bool
}

// ValidAt reports whether the stamp's time-dependent rules still hold at now.
func (s *RoundStamp) ValidAt(now time.Time) bool {
	if s == nil {
		return false
	}
	at := ms(now)
	return at == s.at || (s.at > 0 && at > s.at && (s.validUntil == 0 || at < s.validUntil))
}

// Matches reports whether in (excluding Conversation, Todos, Plans, and Now), sessions, and loc match the
// inputs this stamp was built from. dst is an optional scratch buffer reused to avoid allocations.
func (s *RoundStamp) Matches(dst []byte, in assistantwire.TrayInput, sessions []*proto.Session, loc *time.Location) (bool, []byte) {
	if s == nil || len(in.Feed) > 0 || len(in.Cards) > 0 {
		return false, dst
	}
	if !s.sameZone(loc) {
		return false, dst
	}
	digest, buf := roundDigest(dst, in, sessions, s.updatedAtSensitive)
	return digest == s.digest, buf
}

// Stamp captures the non-to-do inputs and next time boundary of this completed round. Call it after sorting
// all conversations in the round with loc. Returns nil when the round cannot be safely reused (for example,
// when Feed, Cards, or a non-positive Now sentinel are present).
func (r *Round) Stamp(dst []byte, in assistantwire.TrayInput, sessions []*proto.Session, loc *time.Location) (*RoundStamp, []byte) {
	if r == nil || r.analysis == nil || len(in.Feed) > 0 || len(in.Cards) > 0 {
		return nil, dst
	}
	now := ms(r.book.now)
	if now <= 0 {
		return nil, dst
	}
	if loc == nil {
		loc = time.UTC
	}
	validUntil := r.nextDeadline(loc)
	var zoneDeadlines []zoneDeadline
	for _, t := range r.analysis.ptrs {
		if !t.DueAt.IsZero() || t.DueDate == "" {
			continue
		}
		if due, ok := dueBy(t, loc); ok {
			zoneDeadlines = append(zoneDeadlines, zoneDeadline{todo: t, at: due})
		}
	}
	digest, buf := roundDigest(dst, in, sessions, r.book.updatedAtSensitive)
	return &RoundStamp{
		at:                 now,
		validUntil:         validUntil,
		zoneDeadlines:      zoneDeadlines,
		digest:             digest,
		updatedAtSensitive: r.book.updatedAtSensitive,
	}, buf
}

// sameZone reports whether loc gives every zone-dependent due date the same boundary. Other location changes cannot
// affect a tray, and comparing the results also covers caller mutation behind an unchanged pointer and custom DST rules.
func (s *RoundStamp) sameZone(loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	for _, z := range s.zoneDeadlines {
		due, ok := dueBy(z.todo, loc)
		if !ok || due != z.at {
			return false
		}
	}
	return true
}

// nextDeadline returns the earliest Unix millisecond > ms(r.book.now) at which any time-dependent rule in
// tray could change its result for the same to-dos, sessions, interactions, and loc; 0 means no pending deadline.
func (r *Round) nextDeadline(loc *time.Location) int64 {
	now := ms(r.book.now)
	var deadline int64
	note := func(at int64) {
		if at > now && (deadline == 0 || at < deadline) {
			deadline = at
		}
	}
	note(r.analysis.expires)
	for _, s := range r.book.list {
		if s == nil || s.TurnError == "" || s.TurnErrorKind != "usage_limit" {
			continue
		}
		var reset time.Time
		if s.TurnErrorResetsAt != nil && !s.TurnErrorResetsAt.IsZero() {
			reset = *s.TurnErrorResetsAt
		} else if s.Work != nil {
			reset = s.Work.ResetsAt
		}
		if !reset.IsZero() {
			note(ms(reset.Add(usageLimitGrace)) + 1)
		}
	}
	todos := r.analysis.candidates
	if !r.analysis.canPruneAt(now) {
		todos = r.analysis.ptrs
	}
	for _, t := range todos {
		last := r.book.lastActivity(t)
		note(last + shelveAfter.Milliseconds())
		note(last + justDone.Milliseconds())
		if d := ms(t.DoneAt); d > 0 {
			note(d + justDone.Milliseconds())
		}
		if rev := latestReview(t.Supervision); rev != nil {
			if at := ms(rev.At); at > 0 {
				note(at + justDone.Milliseconds())
			}
		}
		if t.Delivery != nil {
			if at := ms(t.Delivery.At); at > 0 {
				note(at + justDone.Milliseconds())
			}
		}
		if due, ok := dueBy(t, loc); ok {
			note(due + 1)
		}
		if pr := t.PRStatus; pr != nil {
			if checked := ms(pr.CheckedAt); checked > 0 {
				note(checked)
				note(checked + prFreshFor.Milliseconds() + 1)
			}
		}
		for i := range t.OtherPRs {
			if checked := ms(t.OtherPRs[i].CheckedAt); checked > 0 {
				note(checked)
				note(checked + prFreshFor.Milliseconds() + 1)
			}
		}
	}
	return deadline
}

func roundDigest(dst []byte, in assistantwire.TrayInput, sessions []*proto.Session, updatedAtSensitive map[agentKey]bool) ([32]byte, []byte) {
	buf := dst[:0]
	buf = appendBool(buf, in.SideFold)
	buf = appendString(buf, string(in.Main))
	buf = appendString(buf, string(in.BackgroundSupervisor))
	buf = appendString(buf, string(in.ConversationMachine))

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(in.Interactions)))
	for i := range in.Interactions {
		ix := &in.Interactions[i]
		buf = appendString(buf, ix.ID)
		buf = appendString(buf, ix.MirrorOf)
		buf = appendString(buf, ix.MachineID)
		buf = appendString(buf, ix.SessionID)
		buf = appendString(buf, ix.Kind)
		buf = appendBool(buf, ix.Delegating)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(ms(ix.CreatedAt)))
		buf = appendString(buf, ix.FoldedUnder)
		buf = appendString(buf, ix.FoldedAs)
		buf = appendString(buf, ix.FoldedSide)
		buf = appendString(buf, ix.FoldedUnderMachineID)
	}

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(sessions)))
	for _, s := range sessions {
		if s == nil {
			buf = append(buf, 0)
			continue
		}
		buf = append(buf, 1)
		var flags byte
		if s.Assistant {
			flags |= 1 << 0
		}
		if s.IsSubagent {
			flags |= 1 << 1
		}
		if s.Starting {
			flags |= 1 << 2
		}
		if s.AwaitsReply {
			flags |= 1 << 3
		}
		if s.BackgroundWorking {
			flags |= 1 << 4
		}
		if s.PendingInteractions > 0 {
			flags |= 1 << 5
		}
		if s.StartError != "" || s.StartErrorCode != "" {
			flags |= 1 << 6
		}
		if hasBackgroundWork(s) {
			flags |= 1 << 7
		}
		buf = append(buf, flags)
		buf = appendString(buf, s.MachineID)
		buf = appendString(buf, s.SessionID)
		buf = appendString(buf, s.State)
		buf = appendString(buf, s.Status)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(ms(s.StateSince)))
		buf = appendString(buf, s.TurnError)
		buf = appendString(buf, s.TurnErrorKind)
		buf = appendString(buf, s.TurnErrorCode)
		var resetsAt int64
		if s.TurnErrorResetsAt != nil {
			resetsAt = ms(*s.TurnErrorResetsAt)
		}
		buf = binary.LittleEndian.AppendUint64(buf, uint64(resetsAt))
		if s.Todo != nil {
			buf = append(buf, 1)
			buf = appendString(buf, s.Todo.ID)
		} else {
			buf = append(buf, 0)
		}
		if w := s.Work; w != nil {
			buf = append(buf, 1)
			buf = appendString(buf, string(w.Phase))
			buf = appendString(buf, string(w.On))
			buf = appendBool(buf, w.Deferred)
			buf = appendString(buf, string(w.InteractionID))
			buf = binary.LittleEndian.AppendUint64(buf, uint64(ms(w.ResetsAt)))
		} else {
			buf = append(buf, 0)
		}
		if h := s.Hierarchy; h != nil {
			buf = append(buf, 1)
			buf = appendString(buf, h.FoldedUnder)
			buf = appendString(buf, h.FoldedAs)
			buf = appendString(buf, h.FoldedSide)
			buf = appendString(buf, h.FoldedUnderMachineID)
			if v := h.View; v != nil {
				buf = append(buf, 1)
				buf = appendString(buf, string(v.Phase))
				buf = appendBool(buf, v.Counted)
				if r := v.Reason; r != nil {
					buf = append(buf, 1)
					buf = appendString(buf, string(r.Kind))
					buf = appendBool(buf, r.Unseen)
				} else {
					buf = append(buf, 0)
				}
			} else {
				buf = append(buf, 0)
			}
			if c := h.Children; c != nil {
				buf = append(buf, 1)
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.NeedsYou))
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.Working))
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.Sides))
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.SidesWorking))
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.SidesNeedsYou))
				buf = binary.LittleEndian.AppendUint64(buf, uint64(c.SidesUnread))
			} else {
				buf = append(buf, 0)
			}
		} else {
			buf = append(buf, 0)
		}
		if len(updatedAtSensitive) > 0 && updatedAtSensitive[agentKey{s.MachineID, s.SessionID}] {
			buf = binary.LittleEndian.AppendUint64(buf, uint64(ms(s.UpdatedAt)))
		}
	}
	return sha256.Sum256(buf), buf
}

func appendBool(dst []byte, v bool) []byte {
	if v {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func appendString(dst []byte, s string) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(s)))
	return append(dst, s...)
}
