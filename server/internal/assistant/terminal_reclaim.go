package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) terminalReclaimAllowed(ctx context.Context, machine string, q assistantwire.TerminalReclaimQuery, now time.Time) bool {
	if q.GraceSeconds <= 0 {
		return false
	}
	prefs, ok := s.savedSettings(ctx)
	if !ok || !quietOn(prefs.HerdrTerminalReclaim) {
		return false
	}
	if !q.GraceOverride && prefs.HerdrTerminalGraceMinutes != nil {
		q.GraceSeconds = int64(idleclose.TerminalGraceMinutes(prefs.HerdrTerminalGraceMinutes)) * 60
	}
	if q.IdleSeconds != nil && *q.IdleSeconds < q.GraceSeconds {
		return false
	}
	if q.SessionID == "" {
		return true // The node found a Persona-owned pane with no associated session.
	}
	sessionID := string(q.SessionID)
	row, listed, err := s.readNodeSession(machine, sessionID)
	if err != nil {
		return false // An unreadable logical index is not evidence that the pane's session is gone.
	}
	if listed && (row.State == proto.StateNeedsYou || row.State == proto.StateWorking ||
		row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.Starting || idleclose.HasUnresolvedCard(row)) {
		return false
	}
	ids := idleclose.CandidateIDs(sessionID, row, listed, row, listed)
	if s.sessionHasPendingInteraction(machine, ids) || s.sessionHasOpenResponsibleTodo(machine, ids) {
		return false
	}
	links := s.sessionLinks()
	for _, id := range ids {
		open, _, _, doneAt := links.Link(machine, id)
		if open || !doneAt.IsZero() && now.Unix()-doneAt.Unix() < q.GraceSeconds {
			return false
		}
		archived, _, err := s.archivedRow(ctx, machine, id)
		if err != nil || archived.ArchiveChangedAt != nil && now.Unix()-archived.ArchiveChangedAt.Unix() < q.GraceSeconds {
			return false
		}
	}
	return row.UpdatedAt.IsZero() || now.Unix()-row.UpdatedAt.Unix() >= q.GraceSeconds
}
