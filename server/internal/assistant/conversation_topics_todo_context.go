package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/topics"
)

// The topics context's read of the track a recovery hook belongs to (contextSpace and the track book, the to-do
// clusters' files). It stays in the root beside the state it reads.

// conversationTopicsRecoverySpace resolves the authoritative space for a RecoveryOnly compaction hook, matching
// Context's space scoping (contextSpace, with a logicalConversationSpace fallback for switched execution segments)
// and failing closed on ambiguous/unknown spaces or tracks with context=none.
func (s *Service) conversationTopicsRecoverySpace(ctx context.Context, p ContextParams) (string, bool) {
	readCtx, cancel := context.WithTimeout(ctx, topics.ContextTimeout)
	defer cancel()

	track, suppressMain, spaceKnown := s.contextSpace(readCtx, p, false)
	if suppressMain {
		return "", false
	}
	if !spaceKnown {
		st, ok := s.store().(topics.ContextStore)
		if !ok {
			return "", false
		}
		c, err := s.topics().ReadPhysicalLogicalConversation(readCtx, st, p.MachineID, p.SessionID)
		if err != nil || c == nil || c.Deleted {
			return "", false
		}
		space, known := s.logicalHistory().LogicalConversationSpace(readCtx, c)
		if !known {
			return "", false
		}
		track = space
	}
	if track != "" {
		if e, ok := s.trackEntryOf(readCtx, track); ok && e.Config.Context == "none" {
			return "", false
		}
	}
	return track, true
}
