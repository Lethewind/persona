package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	codexAnswerTimeout = time.Minute
	codexAskedAgain    = time.Minute
)

const codexAnnouncedFor = 24 * time.Hour

func (s *Service) syncCodexInteractions(machine string, params json.RawMessage) {
	p, ok := codexq.ParseSyncPayload(params)
	if !ok {
		return
	}
	store := s.store()
	lang := s.commandInputLang(p.Interactions)
	listed := codexq.BuildListed(machine, p, store, reservedCard,
		func(ix proto.Interaction) { s.logf("[%s] codex card %s: %v", machine, ix.ID, errReservedCard) },
		func(ix proto.Interaction, input bool) proto.Interaction {
			ix = screencard.CleanTitle(ix)
			if input {
				ix = commandInputCard(lang, ix)
			}
			ix.DecisionClass, ix.ReadOnlyCommand = permissionClass(ix), readOnlyCommand(ix)
			ix.Private = ix.Private || s.justMeNow(ix.MachineID, ix.SessionID)
			ix = s.resolveInteractionSessionTitle(context.Background(), ix)
			if intent, at, found := s.recordedApprovalMirrorIntent(context.Background(), ix); found {
				ix.MirrorMain, ix.CreatedAt = intent, at
			} else if _, ok := s.mainApprovalMirror(context.Background(), ix); ok {
				ix.MirrorMain = true
			}
			return s.bindInteractionTodo(context.Background(), ix)
		})
	s.fleet.mu.Lock()
	m := s.ixMapLocked()
	loadRec := codexq.RecordLoader(store, s.runCtx, historyTimeout)
	recs := codexq.ResolveCollisions(machine, listed, func(id string) (string, bool) {
		if pd := m[id]; pd != nil {
			return pd.ix.MachineID, true
		}
		return "", false
	}, loadRec)
	existing := make([]codexq.ExistingCard, 0, len(m))
	for id, pd := range m {
		existing = append(existing, codexq.NewExistingCard(id, pd.displayInteraction(), pd.codex, pd.answerIntent, pd.answerDelivery, pd.nativeSourceUnknown, pd.nativeTerminalOnly))
	}
	diff := codexq.ReconcileExisting(machine, p.NativeEvidence, p.Facts, existing, listed, sameDurableApprovalOccurrence)
	var changed []*pending
	diff.EachSkipChange(func(id string, canSkip bool) {
		m[id].nativeCanSkip = canSkip
		changed = append(changed, m[id])
	})
	var completed []nativeQuestionOutcome
	diff.EachCompleted(func(id string, out codexq.Outcome) {
		completed = append(completed, nativeQuestionOutcome{p: m[id], Outcome: out})
	})
	var gone, screens []*pending
	diff.EachChanged(func(id string, sourceUnknown, terminalOnly, setTerminal bool) {
		pd := m[id]
		if setTerminal {
			pd.nativeTerminalOnly = terminalOnly
		}
		pd.nativeSourceUnknown = sourceUnknown
		changed = append(changed, pd)
	})
	diff.EachRecheck(func(id string) { codexq.Recheck(m[id].answerRecheck) })
	for _, id := range diff.Gone() {
		gone = append(gone, m[id])
		delete(m, id)
	}
	var added []proto.Interaction
	for _, ix := range listed {
		if codexq.ShouldSkipListed(ix, m[ix.ID] != nil, s.fleet.codexAnswered[ix.ID], func() bool { return hasOwnedNativeCall(m, ix) }) {
			continue
		}
		intent, skip, err := codexq.RestoreListedIntent(s.runCtx(), store, recs[ix.ID], ix, sameDurableApprovalOccurrence, historyTimeout)
		if err != nil {
			s.logf("check skipped Codex call: %v", err)
		}
		if skip {
			continue
		}
		pd := s.newCodexPending(machine, ix, intent)
		for id, old := range m {
			if screencard.CoversScreen(pd.ix, pd.codex) && old.ix.Kind == proto.IxScreen && old.ix.MachineID == ix.MachineID && old.ix.SessionID == ix.SessionID {
				delete(m, id)
				screens = append(screens, old)
			}
		}
		m[ix.ID] = pd
		added = append(added, pd.displayInteraction())
	}
	quiet, announced, ended := codexq.TrackAnnounced(time.Now(), codexAnnouncedFor, codexAskedAgain, s.fleet.codexAnnounced, s.fleet.codexEnded, s.fleet.codexAnswered, diff, added, recs, sameDurableApprovalOccurrence)
	s.fleet.codexAnnounced, s.fleet.codexEnded = announced, ended
	s.fleet.mu.Unlock()
	for _, out := range completed {
		s.settleNativeQuestion(out)
	}
	for _, pd := range changed {
		s.showCodexAnswer(pd)
	}
	for _, old := range screens {
		s.recordEndBy(old.ix.ID, "cancelled", db.EndedByCleared, nil)
		s.finished(old)
	}
	for _, old := range gone {
		if err := s.recordEndOccurrenceStrictBy(old.ix, "cancelled", diff.GoneReason(old.ix.ID), nil); err != nil {
			s.logf("record Codex occurrence outcome: %v", err)
		}
		s.finished(old)
	}
	codexq.PublishAdded(added, quiet, codexPublisher{s})
}

// codexPublisher puts the cards a codex.interactions list added on the apps and the channels (codexq.PublishHooks).
type codexPublisher struct{ s *Service }

func (c codexPublisher) Record(ix proto.Interaction)   { c.s.record(ix) }
func (c codexPublisher) TellApps(ix proto.Interaction) { c.s.tellApps(ix) }
func (c codexPublisher) Show(ix proto.Interaction)     { c.s.show(ix) }
func (c codexPublisher) AskBack(ix proto.Interaction)  { go c.s.larkModule().AskBack(ix, resumeGrace) }
func (c codexPublisher) Announce(ix proto.Interaction) { c.s.announce(ix) }

func hasOwnedNativeCall(m map[string]*pending, ix proto.Interaction) bool {
	for _, e := range m {
		if e.answerIntent != nil && codexq.SameNativeCall(e.ix, ix) {
			return true
		}
	}
	return false
}

func (s *Service) newCodexPending(machine string, ix proto.Interaction, intent *db.CodexQuestionIntent) *pending {
	pd := s.codexPending(machine, ix)
	if intent != nil {
		pd.answerIntent, pd.answerDelivery = intent, proto.QueueAnswer(intent.At).AfterAttempt(proto.AnswerUnconfirmed)
	}
	pd.nativeSourceUnknown, pd.ix.QuestionSourceUnavailable = ix.QuestionSourceUnavailable, false
	if ix.IsNativeCodexQuestion() {
		pd.nativeTerminalOnly, pd.ix.TerminalOnly = ix.TerminalOnly, false
	}
	if proto.IsCommandInputCard(ix) {
		return s.commandInputPending(machine, ix)
	}
	return pd
}

func (s *Service) codexPending(machine string, ix proto.Interaction) *pending {
	ix.AlwaysHonored, ix.ToolTitle, ix.ToolNameTitle, ix.NoHandBack = nil, "", "", false
	p := &pending{ix: ix, codex: true, nativeCanSkip: ix.CanCancel}
	p.local = func(answerCtx context.Context, r proto.Resolution) error {
		return codexq.AnswerLocal(answerCtx, ix, r, codexAnswerTimeout, codexAskedAgain, codexCard{s, p, ix, machine})
	}
	return p
}

func (c codexCard) OnDismiss(ctx context.Context) {
	c.s.fleet.mu.Lock()
	delete(c.s.fleet.codexAnnounced, c.ix.ID)
	delete(c.s.fleet.codexEnded, c.ix.ID)
	c.s.fleet.mu.Unlock()
	c.s.cardBurstTracker().ResetPattern(c.s.cardBurstScope(ctx, c.ix), c.ix)
}

func (c codexCard) MarkEnded(ended time.Time) {
	c.s.fleet.mu.Lock()
	if cur := c.s.ixMapLocked()[c.ix.ID]; cur == nil || sameDurableApprovalOccurrence(cur.ix, c.ix) {
		if c.s.fleet.codexEnded == nil {
			c.s.fleet.codexEnded = make(map[string]time.Time)
		}
		c.s.fleet.codexEnded[c.ix.ID] = ended
	}
	c.s.fleet.mu.Unlock()
}

func (c codexCard) Reopen() {
	c.s.fleet.mu.Lock()
	reopened := c.s.ixMapLocked()[c.ix.ID] == nil
	if reopened {
		c.s.ixMapLocked()[c.ix.ID] = c.p
	}
	c.s.fleet.mu.Unlock()
	if reopened {
		c.s.show(c.ix)
	}
}
