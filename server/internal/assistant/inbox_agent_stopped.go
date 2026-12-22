package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// An Agent linked by an item's agent chain entry reports each settled stop back to that item. The chain entry's At
// keeps the display order; its TurnAt is the node's activity time, the only clock the once-per-stop check compares.
// That makes the check survive a manager restart without mixing the hub's and the node's clocks.

// inboxAgentTurnSettled is called after a turn stayed still. Look up the session again: more input or background work
// may have arrived during the settle window. Failed turns count as stopped, as they do in spawnedTurnSettled.
func (s *Service) inboxAgentTurnSettled(ctx context.Context, machine, sid string) {
	if s.inboxReady(ctx) != nil || !s.inboxHasAgentLink(machine, sid) {
		return
	}
	sess, ok := s.decoratedSession(machine, sid)
	if !ok {
		sess, ok = s.session(ctx, machine, sid)
	}
	if !ok {
		return
	}
	sess.MachineID = machine
	s.recordInboxAgentStops(ctx, sess)
}

// inboxHasAgentLink: an open item links this session as an Agent. The item lookup comes before the node call so every
// unrelated turn does not cost one. Callers have checked inboxReady.
func (s *Service) inboxHasAgentLink(machine, sid string) bool {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.open() && inboxItemLinksAgent(it, machine, sid) {
			return true
		}
	}
	return false
}

// inboxAgentStopState is the same settled check as spawnedTurnSettled, plus the node's own queued input and any wait
// for the user (blocked, needs_you or a pending interaction). A failure is a stop even with queued or background work.
func (s *Service) inboxAgentStopState(sess proto.Session) (settled, failed bool, detail string) {
	turnError, _ := latestTurnError(sess)
	return inboxreconcile.AgentStopState(sess, turnError, s.queuedFor(sess.SessionID), backgroundRunning(sess))
}

// recordInboxAgentStops records sess's current stop once on every open item that links it. Each item has its own
// marker and notification: two matters may deliberately share an Agent. A save that is undone does not wake anyone.
// False means it stopped being settled, or a write was undone; sweep must wait for the next pass rather than turn an
// unrecorded stop into a timeout. Task supervision notices are independent and never replace the Inbox wake.
func (s *Service) recordInboxAgentStops(ctx context.Context, sess proto.Session) bool {
	settled, failed, detail := s.inboxAgentStopState(sess)
	if !settled {
		return false
	}
	if key := inboxreconcile.SessionUpstreamFailureReasonKey(sess); failed && key != "" {
		detail = i18n.T(s.lang(ctx), key)
	}
	agentCfg := s.inboxConfig(ctx).Agent
	b := &s.inbox
	now := time.Now().UTC()
	var writes []*inboxWrite
	fresh := map[*InboxItem]bool{}
	deliver := map[*inboxWrite]bool{}
	var autoNotifies map[*inboxWrite]assistantwire.Notification
	b.mu.Lock()
	for _, it := range b.items {
		linked, duplicate := inboxAgentStopDuplicate(it, sess)
		a := it.Agent
		if !it.open() || !linked || a != nil && a.savingRetry {
			continue
		}
		latest := inboxLatestAgentLink(it)
		current := latest != nil && latest.MachineID == sess.MachineID && latest.SessionID == sess.SessionID
		retry := agentCfg.Enabled && current && a != nil && a.hasRetryNote() && it.Handling != nil && it.Handling.State == HandlingAgent
		if duplicate && !retry {
			continue
		}
		w := beginWrite(it)
		reuseSlot := inboxConversationRunning(it)
		if !duplicate {
			turnAt := sess.UpdatedAt.UTC()
			key := "assistant-inbox_chain.agent_stopped"
			if failed {
				key += "_failed"
			}
			b.chainAdd(it, InboxChainEntry{Kind: ChainAgentStopped, At: inboxAgentStopDisplayTime(it, sess, now), TurnAt: &turnAt,
				Text: i18n.T(b.userLang(), key), Detail: detail, Via: ViaAgent,
				Link: &InboxChainLink{Type: LinkSession, MachineID: sess.MachineID, SessionID: sess.SessionID}})
		}
		note := inboxNote{Name: prompts.NoteAgentStopped, Text: detail, Failed: failed,
			Machine: sess.MachineID, Session: sess.SessionID}
		if retry {
			b.tell(it, note, false, now)
			b.wakeInboxRetry(it, now)
			deliver[w] = true
		} else if agentCfg.Enabled && a != nil && a.SessionID != "" && !(current && it.Handling != nil && it.Handling.State == HandlingFailed) {
			if current {
				// A stopped current Agent is never a state to restore; an earlier waiting restoration point stays intact.
				// HandlingAgent or waiting remains visible until admission, so a held stop consumes no looking slot.
				if a.Back == HandlingAgent {
					a.Back = ""
				}
				b.queueInboxWake(it, note, reuseSlot, now)
				fresh[it] = a.DeferredAt != nil
			} else {
				// An older Agent's result is informational only and neither flushes a held wake nor reserves capacity.
				b.tell(it, note, false, now)
			}
			deliver[w] = true
		}
		if a != nil && a.AutoAgentNotify != nil && inboxautoagent.MatchesStoppedAgent(a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID, sess.MachineID, sess.SessionID, current) {
			if failed {
				if autoNotifies == nil {
					autoNotifies = map[*inboxWrite]assistantwire.Notification{}
				}
				autoNotifies[w] = inboxautoagent.BuildFailedNotification(b.userLang(), it.ID, it.Title, detail,
					cmp.Or(a.MachineID, sess.MachineID), cmp.Or(a.SessionID, sess.SessionID), a.AutoAgentNotify.TriggerVersion)
				a.AutoAgentNotify = nil
			} else if deliver[w] {
				a.AutoAgentNotify.AgentStopped, a.AutoAgentNotify.AgentFailed = true, false
			} else {
				if autoNotifies == nil {
					autoNotifies = map[*inboxWrite]assistantwire.Notification{}
				}
				autoNotifies[w] = inboxautoagent.BuildReadyNotification(b.userLang(), it.ID, it.Title, detail, "",
					cmp.Or(a.MachineID, sess.MachineID), cmp.Or(a.SessionID, sess.SessionID), a.AutoAgentNotify.TriggerVersion)
				a.AutoAgentNotify = nil
			}
		}
		writes = append(writes, w)
	}
	b.admitFreshInboxWakes(agentCfg, now, fresh)
	for _, w := range writes {
		b.settle(w)
	}
	b.mu.Unlock()

	s.saveWrites(ctx, writes, "an Agent's stop")
	saved := true
	for _, w := range writes {
		if w.undone {
			saved = false
			continue
		}
		if deliver[w] {
			s.tellSoon(ctx, w.it)
		}
		if n, ok := autoNotifies[w]; ok {
			sendInboxAutoAgentNotification(ctx, s, n)
		}
	}
	return saved
}

// inboxItemLinksAgent: an agent entry, not merely a handling or agent_stopped entry, links machine/session.
func inboxItemLinksAgent(it *InboxItem, machine, sid string) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool { return e.Kind == ChainAgent && inboxChainSession(e, machine, sid) })
}

// inboxAgentStopDuplicate reads the item's persisted stop marker. A newer agent link for the same session starts a new
// assignment. Otherwise the stop is new only when the node's activity time moved past the last recorded TurnAt.
func inboxAgentStopDuplicate(it *InboxItem, sess proto.Session) (linked, duplicate bool) {
	return inboxreconcile.AgentStopDuplicate(it.Chain,
		func(e InboxChainEntry) bool { return inboxChainSession(e, sess.MachineID, sess.SessionID) },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgent },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgentStopped },
		sess.UpdatedAt)
}

func inboxChainSession(e InboxChainEntry, machine, sid string) bool {
	return e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID == machine && e.Link.SessionID == sid
}

// inboxAgentStopDisplayTime keeps chain timestamps nondecreasing, including across a slow node's clock. This is only
// display bookkeeping; deduplication never compares sess.UpdatedAt with this hub-side time.
func inboxAgentStopDisplayTime(it *InboxItem, sess proto.Session, now time.Time) time.Time {
	var last time.Time
	if n := len(it.Chain); n > 0 {
		last = it.Chain[n-1].At
	}
	return inboxreconcile.AgentStopDisplayTime(sess.UpdatedAt, last, now)
}

// inboxSessionDeleted reports whether (machine, sid) is recorded deleted in Persona's deletion ledger.
func inboxSessionDeleted(ctx context.Context, s *Service, machine, sid string) bool {
	if sid == "" {
		return false
	}
	if machine == "" {
		if st, ok := s.store().(durableConversationDeletions); ok {
			deleted, err := st.ConversationDeletedID(ctx, sid)
			return err == nil && deleted
		}
		rows, err := s.deletedConversationsSnapshot(ctx)
		return err == nil && inboxreconcile.MapKeySet(rows, func(r deletedConversation) string { return r.ID })[sid]
	}
	_, deleted, err := s.deletedConversation(ctx, machine, sid)
	return err == nil && deleted
}

// inboxAgentSession separates an unreachable/unlisted node or unconfirmed cache miss from a reachable
// node authoritatively confirming the session is gone or deleted.
func (s *Service) inboxAgentSession(ctx context.Context, machine, sid string) (sess proto.Session, found, reachable bool) {
	if inboxSessionDeleted(ctx, s, machine, sid) {
		return proto.Session{}, false, true
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": sid}, &res); err != nil {
		return proto.Session{}, false, inboxreconcile.SessionSendGone(err)
	}
	if !res.OK {
		if s.logicalHistory().PhysicalDevices() == nil {
			return proto.Session{}, false, true
		}
		if !s.currentConnectionListed(machine) {
			return proto.Session{}, false, false
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		infoErr := s.call(cctx, machine, "session.info", map[string]any{"session_id": sid}, nil)
		cancel()
		return proto.Session{}, false, inboxreconcile.SessionInfoConfirmedMissing(infoErr)
	}
	if res.Session.IsDeleted() {
		return proto.Session{}, false, true
	}
	res.Session.MachineID = machine
	return res.Session, true, true
}

// inboxLatestAgentLink is the sub-session HandlingAgent currently waits on.
func inboxLatestAgentLink(it *InboxItem) *InboxChainLink {
	e, ok := inboxreconcile.LatestMatching(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainAgent && e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID != "" && e.Link.SessionID != ""
	})
	if !ok {
		return nil
	}
	link := *e.Link
	return &link
}
