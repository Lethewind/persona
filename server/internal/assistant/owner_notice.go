package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stable block prefix and byte cap stay available to the root integration tests; the pure
// renderer (template, rune-safe clipping, age formatting) lives in the inturn package.
const (
	ownerNoticePrefix        = inturn.OwnerNoticePrefix
	ownerNoticeBlockMaxBytes = inturn.OwnerNoticeBlockMaxBytes
)

// ownerNoticeText returns the notice for the calling conversation's currently-unannounced verified owner quotes.
// It must be called without holding b.mu; the lock is taken inside.
func (s *Service) ownerNoticeText(sessionID string) string {
	if s == nil {
		return ""
	}
	return s.relays.ownerNoticeText(sessionID, time.Now().UTC())
}

// ownerNoticeText returns the notice for the calling conversation's currently-unannounced verified owner quotes.
// It must be called without holding b.mu; the lock is taken inside.
func (b *relayBook) ownerNoticeText(sessionID string, now time.Time) string {
	return b.ownerNoticeTextFiltered(sessionID, now, nil)
}

// ownerNoticeTextFiltered is ownerNoticeText with an exclusion predicate evaluated under the relay lock; the predicate
// must not call back into the relay book (lock order: relay lock -> in-turn book lock only).
func (b *relayBook) ownerNoticeTextFiltered(sessionID string, now time.Time, exclude func(relayMsg) bool) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var quotes inturn.Quotes
	for _, m := range b.st.Queue[sessionID] {
		if m.Quote == nil || exclude != nil && exclude(m) {
			continue
		}
		at := m.At
		if at.IsZero() {
			at = m.QueuedAt
		}
		quotes.Add(relayMsgID(sessionID, m), m.From, m.FromTitle, m.Quote.Text, at)
	}
	return quotes.Notice(&b.ownerNoticeAnnounced, sessionID, now)
}

// appendOwnerWaitingNotice is the tools.go hook: it appends the notice as a separate second text block without
// touching the first block's JSON. When there is no notice it returns result unchanged (same slice header and
// contents), preserving the byte-for-byte no-wait contract.
func appendOwnerWaitingNotice(result proto.ToolResult, sessionID string, s *Service) proto.ToolResult {
	if s == nil || s.a2aInTurn.Busy(sessionID) {
		// An outstanding claim must not clear the existing announcement marks.
		return result
	}
	notice := s.relays.ownerNoticeTextFiltered(sessionID, time.Now().UTC(), func(m relayMsg) bool {
		once := relayMsgID(sessionID, m)
		return s.a2aInTurn.HasMatching(sessionID, func(n inTurnNote) bool {
			return n.Conv != nil && a2ahop.MsgID(sessionID, *n.Conv) == once
		})
	})
	if notice == "" {
		return result
	}
	result.Content = append(result.Content, proto.TextResult(notice, false).Content...)
	return result
}
