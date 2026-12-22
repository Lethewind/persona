package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const staleOwnerEscalationsKey = "assistant.stale_todo_owner_escalations"

// escalateStaleTodoOwner sends a direct owner notice for an old unplanned to-do. Never-started to-dos have no review
// supervisor, so task_review(needs_user) would reject many of them; a stable notification plus the to-do link avoids
// inventing custody or writing a review state. A separate durable phase map prevents repeat notices across scans and
// manager replacement without changing the to-do, dispatching an Agent or closing it.
func (s *Service) escalateStaleTodoOwner(ctx context.Context, t Todo, phase string) {
	if s.store() == nil {
		return
	}
	s.supervise.staleOwnerMu.Lock()
	defer s.supervise.staleOwnerMu.Unlock()
	var seen map[string]string
	if _, err := s.store().Setting(ctx, staleOwnerEscalationsKey, &seen); err != nil {
		s.logf("stale todo %s: read owner escalation ledger: %v", t.ID, err)
		return
	}
	if seen[t.ID] == phase {
		return
	}
	lang := s.lang(ctx)
	title := i18n.T(lang, "assistant-schedule.owner_notice_title")
	body := i18n.T(lang, "assistant-schedule.owner_notice_body", i18n.Args{"title": t.Title})
	sum := sha256.Sum256([]byte(t.ID + "\x00" + phase))
	id := "stale-owner-" + hex.EncodeToString(sum[:16])
	cfg := s.settings(ctx)
	session := t.Origin
	if session == "" {
		session = cfg.Main
	}
	res, err := s.pushResult(withCard(ctx, cardStaleTodoOwner), Notification{
		ID: id, Subtitle: "Persona", DeviceID: cfg.MachineID, SessionID: session,
		Title: title, Body: body, Level: "P1", RelatedKey: "stale-todo:" + t.ID,
		Link: todoLink(s.webBase(ctx), t.ID),
	})
	if err != nil {
		s.logf("stale todo %s: owner escalation: %v", t.ID, err)
		return
	}
	s.recordNotification(ctx, notificationEntry{
		id: id, pushLevel: "P1", kind: assistantwire.NotificationKindNotifyUser, source: "stale_todo",
		title: title, body: body, machineID: cfg.MachineID, sessionID: session, todoID: t.ID,
		held: res.Held, heldReason: res.Reason,
	})
	if seen == nil {
		seen = make(map[string]string)
	}
	seen[t.ID] = phase
	if err := s.store().PutSetting(ctx, staleOwnerEscalationsKey, seen); err != nil {
		// The notice was already sent. A later restart may retry the phase if this write failed, matching the
		// at-least-once behavior of other supervision delivery receipts.
		s.logf("stale todo %s: save owner escalation receipt: %v", t.ID, err)
	}
}
