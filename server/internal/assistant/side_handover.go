package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Side conversation supervision handover (#8043, #13657, docs/assistant/unified-entry.md "Supervision").
//
// Live side conversations supervise the tasks they dispatch. When a side conversation is archived or gone, its open
// tasks move to the main conversation's follow-up immediately, once, with a notice explaining why. When a live side
// conversation leaves a review waiting for sideReviewAfter while it is not in a turn, the review is handed to main too.
// In both cases, origin stays on the task so main chat keeps the origin attribution and link, and the supervisor swap
// takes the task's review lock so exactly one conversation can review a task at a time.

// sideReviewAfter is how long a task may wait for a side conversation's review before the review is handed to the
// main conversation's follow-up.
var sideReviewAfter = 30 * time.Minute

// handOverUnreviewed, from the supervision loop's watch (superviseWatch): moves open tasks of archived or gone side
// conversations to main chat immediately, and hands over tasks that waited for a live side conversation's review past
// sideReviewAfter.
func (s *Service) handOverUnreviewed(ctx context.Context, now time.Time) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" {
		return
	}
	if err := s.supervisors(ctx).ReconcileSpaces(ctx); err != nil {
		s.logf("reconcile space supervisors: %v", err)
	}
	statuses := map[string]string{} // each side conversation's gone/archived status is checked once
	originKnown := map[string]bool{}
	away := map[string]bool{} // each live side conversation is asked after once
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.Supervision != nil && !t.closedForGood() }) {
		v := t.Supervision
		side := v.Supervisor
		if !s.sideSupervisor(ctx, side) {
			continue
		}
		status, checked := statuses[side]
		if !checked {
			var missing bool
			status, originKnown[side], missing = s.sideConversationRead(ctx, cfg, side)
			status = s.supervise.absenceStreaks.Gate(side, status, missing) // consecutive watches only (#33509)
			statuses[side] = status
		}
		if !originKnown[side] {
			continue // an unreadable origin book holds both immediate and review-timeout handover
		}
		if status != "" {
			s.handOverSideTask(ctx, t, side, cfg.Main, status)
			continue
		}
		if convpins.HasPin(cfg.PinnedConversations, side) {
			continue // pinned conversations are durable lines; do not silently hand their pending reviews to main after 30m
		}
		if t.DoneAt != nil || v.state(t) != reviewPending || now.Sub(v.UpdatedAt) < sideReviewAfter {
			continue
		}
		if _, asked := away[side]; !asked {
			away[side] = s.conversationAway(ctx, cfg, side)
		}
		if away[side] {
			s.handOverReview(ctx, t, side, cfg.Main, now)
		}
	}
}

// handOverArchivedSide immediately hands open tasks supervised by a newly archived side conversation to main chat.
func (s *Service) handOverArchivedSide(ctx context.Context, id string) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || !s.sideSupervisor(ctx, id) {
		return
	}
	machine := s.directionMachine(ctx, cfg, id)
	if _, known := s.inboxOrigin(ctx, machine, id); !known {
		return // retry through the next watch after the origin book recovers
	}
	s.handOverOpenWork(ctx, id, cfg.Main, "archived")
}

func (s *Service) handOverEndedSeat(ctx context.Context, id string) {
	if main := s.settings(ctx).Main; main != "" && id != main && !s.supervisionRoleOf(ctx, id).IsLeader() {
		s.handOverOpenWork(ctx, id, main, "ended")
	}
}

func (s *Service) handOverOpenWork(ctx context.Context, id, main, reason string) {
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool {
		return !t.closedForGood() && t.Supervision != nil && t.Supervision.Supervisor == id
	}) {
		s.handOverSideTask(ctx, t, id, main, reason)
	}
}

// sideSupervisor: supervisor is a side conversation that supervises what it handed out: not the main
// conversation, a leader conversation, the background supervisor or a task leader's agent.
func (s *Service) sideSupervisor(ctx context.Context, supervisor string) bool {
	return supervisor != "" && !s.isLeaderRef(supervisor) && s.supervisionRoleOf(ctx, supervisor) == supervisionrole.RoleSide()
}

// sideDigestWaits reports that a side conversation must not receive a supervision digest. Inbox handling conversations
// are read-only, and conversations known to be archived or deleted stay asleep until handOverSideTask moves the ledger.
// Unknown origin also waits. A conversation that is only missing from the machine's session list keeps its routing
// (#18782): handOverUnreviewed moves its ledger and queue at the next watch, escalateStaleSupervisorRelays tells main
// about a queue it leaves undelivered, and with no main conversation set there is no handover to wait for.
// Inconclusive session or runtime inventory keeps the existing routing behavior too.
func (s *Service) sideDigestWaits(ctx context.Context, cfg Settings, id string) bool {
	if !s.sideSupervisor(ctx, id) {
		return false
	}
	status, known, missing := s.sideConversationRead(ctx, cfg, id)
	return !known || status != "" && !missing
}

// sideConversationStatus returns "archived" when id is archived or is an Inbox handling conversation, "gone" when
// the machine confirms id is deleted, missing or no longer an assistant conversation, or "" when id is live or cannot
// be determined right now.
func (s *Service) sideConversationStatus(ctx context.Context, cfg Settings, id string) string {
	status, _, _ := s.sideConversationRead(ctx, cfg, id)
	return status
}

// sideConversationRead reports status plus whether the origin book was read and whether "gone"
// rests only on id being absent from a complete list (missing): that may hand tasks over but is
// not a fact a digest's routing waits on.
func (s *Service) sideConversationRead(ctx context.Context, cfg Settings, id string) (status string, known, missing bool) {
	machine := s.directionMachine(ctx, cfg, id)
	inbox, known := s.inboxOrigin(ctx, machine, id)
	if !known {
		return "", false, false
	}
	if inbox {
		return "archived", true, false
	}
	if s.archive().Has(id) {
		return "archived", true, false
	}
	if machine == "" {
		return "", true, false
	}
	if c, ok := s.session(ctx, machine, id); ok {
		return taskapp.SideConversationListedStatus(c), true, false
	}
	if d, ok := s.device(ctx, machine); !ok || !d.Online || !d.Reachable {
		return "", true, false
	}
	list, err := s.sessions(ctx, machine)
	if err != nil {
		return "", true, false
	}
	for _, c := range list {
		if c.SessionID == id {
			return taskapp.SideConversationListedStatus(c), true, false
		}
	}
	if _, deleted, err := s.deletedConversation(ctx, machine, id); err == nil && deleted {
		return "gone", true, false
	}
	probeMissing := s.probeUnlistedSession(ctx, machine, id, false) == sessionPresenceMissing
	if taskapp.AbsencePassConfirms(taskapp.SideRuntimeInventoryReady(id, "", list), false, probeMissing) {
		return "gone", true, true // gated across independent watches by handOverUnreviewed
	}
	return "", true, false
}

// conversationAway: conversation id on its computer is not in a turn, as far as that computer can say: it is
// listed and neither working nor starting (a turn may be the review itself, and what is queued behind a turn goes in
// when it ends), it is no assistant conversation any more, or it is gone from the list. A machine that cannot say now
// says nothing: neither does a list with no assistant conversation at all, which is what the manager has from its
// start until the node has connected and listed (backgroundThere).
func (s *Service) conversationAway(ctx context.Context, cfg Settings, id string) bool {
	machine := s.directionMachine(ctx, cfg, id)
	if machine == "" {
		return false
	}
	inTurn := func(c proto.Session) bool { return c.Assistant && (c.Status == proto.StatusWorking || c.Starting) }
	if c, ok := s.session(ctx, machine, id); ok {
		if taskapp.UnconfirmedSideRow(c) {
			return false // scan-gap degraded row: cannot prove away (#33509)
		}
		return !inTurn(c)
	}
	if d, ok := s.device(ctx, machine); !ok || !d.Online || !d.Reachable {
		return false
	}
	list, err := s.sessions(ctx, machine)
	if err != nil {
		return false
	}
	if found, away := taskapp.AwayFromList(list, id); found {
		return away
	}
	// A list omission is not an away fact: the gone path's cross-watch streak owns it (#33509 P1).
	_, deleted, err := s.deletedConversation(ctx, machine, id)
	return err == nil && deleted
}

func (s *Service) restoreOriginAllowed(ctx context.Context, self string, t Todo, target string) bool {
	cfg := s.settings(ctx)
	return taskapp.PlanRestore(s.isMain(ctx, self), target != "", !t.closedForGood(), s.ordinarySideEligible(ctx, target), t.Supervision != nil && t.Supervision.Supervisor == cfg.Main, target == t.Origin) == taskapp.RestoreAllowed // #33509
}

// Check both owner and intent after joining the routing order. The same address
// can have acquired a later assignment while this handoff waited.
func (s *Service) moveHandoverAsks(ctx context.Context, t Todo, side, to string) bool {
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	cur, ok := s.todoNow(t.ID)
	if !ok || cur.closedForGood() || cur.Cancelled() || cur.Supervision == nil || cur.Supervision.Supervisor != to || cur.Supervision.transferID != t.Supervision.transferID {
		return false
	}
	if err := s.transferPendingAsks(ctx, cur); err != nil {
		s.logf("task %s: transfer pending signals from %s to %s: %v", t.ID, short(side), short(to), err)
	}
	return true
}

// Both an overdue review and a departed side conversation hand off the
// committed ledger. Keep the acceptance turn outside the routing lock.
func (s *Service) handoverLedger(ctx context.Context, t *Todo, side, to string, review bool) (time.Time, bool) {
	var since time.Time
	turn := s.accept.BeginTurn(t.ID)
	v, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		*t = cur
		return !cur.closedForGood() && (!review || cur.DoneAt == nil)
	}, func(v *Supervision) bool {
		if v.Supervisor != side || review && v.state(*t) != reviewPending {
			return false
		}
		since = v.UpdatedAt
		v.assignSupervisor(to)
		return true
	})
	turn.End()
	if err != nil {
		s.logf("task %s: hand over from %s to %s: %v", t.ID, short(side), short(to), err)
		return since, false
	}
	t.Supervision = &v
	return since, changed && s.moveHandoverAsks(ctx, *t, side, to)
}

// handOverSideTask atomically moves an open task supervised by a gone or archived side conversation to main chat's
// follow-up, transfers any pending signals/asks, posts a one-time notice explaining why, and re-signals review if needed.
func (s *Service) handOverSideTask(ctx context.Context, t Todo, side, to, reason string) {
	if _, ok := s.handoverLedger(ctx, &t, side, to, false); !ok {
		return
	}
	s.logf("task %s: side conversation %s is %s; the main conversation's follow-up takes it over", t.ID, short(side), reason)
	s.taskCard(ctx, to, t.ID, wakeActive)
	s.sideHandoverNotice(ctx, t, side, to, reason)
	if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil && t.Supervision.state(cur) == reviewPending {
		detail := "派出它的对话已不存在，转给你跟进验收" // i18n-ignore: the supervision message is the assistant's prompt
		if reason == "archived" {
			detail = "派出它的对话已归档，转给你跟进验收" // i18n-ignore: the supervision message is the assistant's prompt
		}
		if reason == "ended" {
			detail = i18n.T(s.lang(ctx), "assistant-supervisors.ended", i18n.Args{"title": t.Title})
		}
		s.signalHandedOverReview(t.ID, to, reviewKey(t.Supervision), detail)
	}
}

// sideHandoverNotice writes a one-time notice into main chat's feed and records an internal relay
// so main chat knows why the task moved without pushing internal supervision housekeeping to the owner.
func (s *Service) sideHandoverNotice(ctx context.Context, t Todo, side, to, reason string) {
	cfg := s.settings(ctx)
	l := s.lang(ctx)
	convName := s.originDisplayName(ctx, cfg, side)
	key := "assistant-tasks.side_handover_gone"
	if reason == "ended" {
		key = "assistant-supervisors.ended"
	}
	if reason == "archived" {
		key = "assistant-tasks.side_handover_archived"
	}
	title := i18n.T(l, "assistant-tasks.side_handover_title", i18n.Args{"title": t.Title})
	body := i18n.T(l, key, i18n.Args{"title": t.Title, "origin": convName})
	feedID := "side_handover_" + t.ID + "_" + side + "_" + to
	fresh, err := s.appendFeedOnce(ctx, feedID, to, feedNotice, t.ID, noticeBody{Text: body})
	if err != nil {
		s.logf("task %s: handover notice feed: %v", t.ID, err)
		return
	}
	if !fresh {
		return
	}
	if _, ok := s.keepRelayLater(to, relayMsg{
		From:      "side_handover",
		FromTitle: title,
		Tool:      "side_handover",
		Text:      body,
		At:        time.Now().UTC(),
		Internal:  true,
	}); ok {
		s.publish(ctx)
	}
}

// handOverReview makes conversation to (the main one) the supervisor of task t, which waited for side conversation
// side's review, and signals the review again addressed to recipient to, so to gets its own deduplication fingerprint
// while the previous supervisor's receipt stays intact and, the ledger no longer naming a side conversation, this
// handover runs only once. A task reviewed, sent back to work or moved meanwhile is left alone.
func (s *Service) handOverReview(ctx context.Context, t Todo, side, to string, now time.Time) {
	since, ok := s.handoverLedger(ctx, &t, side, to, true)
	if !ok {
		return
	}
	waited := now.Sub(since)
	s.logf("task %s: conversation %s left its review waiting for %s; the main conversation's follow-up takes it over",
		t.ID, short(side), waited.Round(time.Minute))
	detail := fmt.Sprintf("派出它的对话过了 %d 分钟没验收，转给你验收", int(waited.Minutes())) // i18n-ignore: the supervision message is the assistant's prompt
	s.signalHandedOverReview(t.ID, to, reviewKey(t.Supervision), detail)
}

// signalHandedOverReview emits a handed-over sigReview scoped to recipient to.
// Setting Recipient preserves the previous supervisor's deduplication receipt while giving to its own fingerprint and
// ensuring digestEntry verifies that to still supervises the task; clearing any matching early sent entry lets a
// same-key handover (such as an external-PR wake or same-microsecond update) pass admission.
func (s *Service) signalHandedOverReview(todoID, to, key, detail string) {
	g := superviseSignal{Todo: todoID, Kind: sigReview, Key: key, Recipient: to, Detail: detail}
	s.supervise.mu.Lock()
	s.supervise.forgetToldLocked(g)
	s.supervise.mu.Unlock()
	s.signal(g)
}
