package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexAnswerTimeout, codexAskedAgain = time.Minute, time.Minute

const codexAnnouncedFor = 24 * time.Hour

func (s *Service) syncCodexInteractions(machine string, params json.RawMessage) {
	p, ok := codexq.ParseSyncPayload(params)
	if !ok {
		return
	}
	store := s.store()
	lang := s.commandInputLang(p.Interactions)
	listed := codexq.BuildListed(machine, p, store, approvaldurable.ReservedCard,
		func(ix proto.Interaction) { s.logf("[%s] codex card %s: %v", machine, ix.ID, errReservedCard) },
		func(ix proto.Interaction, input bool) proto.Interaction {
			ix = screencard.CleanTitle(ix)
			if input {
				ix = commandInputCard(lang, ix)
			}
			ix.DecisionClass, ix.ReadOnlyCommand = permissionClass(ix), readOnlyCommand(ix)
			ix.Private = ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID)
			ix = s.resolveInteractionSessionTitle(context.Background(), ix)
			if intent, at, found := s.recordedApprovalMirrorIntent(context.Background(), ix); found {
				ix.MirrorMain, ix.CreatedAt = intent, at
			} else if _, ok := s.mainApprovalMirror(context.Background(), ix); ok {
				ix.MirrorMain = true
			}
			return s.bindInteractionTodo(context.Background(), ix)
		})
	got := s.fleet.cards.SyncListed(cardbook.NodeList{
		Machine: machine, Evidence: p.NativeEvidence, Facts: p.Facts, Cards: listed, Record: codexq.RecordLoader(store, s.runCtx, historyTimeout),
		ArchivedSessions: p.ArchivedSessions, ArchivedThrough: p.ArchivedThrough,
		Intent: func(rec *db.InteractionRecord, ix proto.Interaction) (*db.CodexQuestionIntent, bool) {
			intent, skip, err := codexq.RestoreListedIntent(s.runCtx(), store, rec, ix, askround.SameDurableOccurrence, historyTimeout)
			if err != nil {
				s.logf("check skipped Codex call: %v", err)
			}
			return intent, skip
		},
		Answer: s.answerNodeCard, KeepFor: codexAnnouncedFor, AskAgain: codexAskedAgain,
	}, time.Now())
	for card, out := range got.Settled {
		s.settleNativeQuestion(card, out)
	}
	s.endDepartedCodexQuestions(machine)
	codexq.Recheck(got.Rechecks...) // after the cards of a session that is over ended: their workers send nothing
	for _, card := range got.Changed {
		s.showCodexAnswer(card)
	}
	for _, card := range got.Screens {
		ix := s.fleet.cards.Interaction(card)
		s.recordEndBy(ix.ID, "cancelled", db.EndedByCleared, nil)
		s.finished(card)
	}
	for _, card := range got.Gone {
		ix := s.fleet.cards.Interaction(card)
		if err := s.recordEndOccurrenceStrictBy(ix, "cancelled", got.GoneReason(ix.ID), nil); err != nil {
			s.logf("record Codex occurrence outcome: %v", err)
		}
		s.finished(card)
	}
	codexq.PublishAdded(got.Added, got.Quiet, s.fleet.codexTurn.Take, s.pendingIx, s.record, func(ix proto.Interaction) { s.tellApps(ix) }, s.show, func(ix proto.Interaction) { go s.channelInteractionBack(ix) }, s.announce)
}

// endDepartedCodexQuestions ends machine's native Codex questions whose session is over (codexq.Departed), every machine's for "". One whose answer is at the node stays for that attempt's result, and is asked about again after it.
func (s *Service) endDepartedCodexQuestions(machine string) {
	release := s.fleet.codexTurn.Take() // no first save of a card is being written; the evidence is read after it
	over := codexq.Weigh(machine, s.fleet.cards.Views(), s.agentArchives.snapshot.ArchivedAtSession, s.logicalHistory().NodeSessionNoDB, screencard.Ended)
	ended := s.fleet.cards.EndDeparted(machine, over, nativeCardStore{s})
	release()
	for _, card := range ended {
		s.finished(card)
	}
}

// answerNodeCard sends the answer to a card a node listed for a Codex terminal, or for a command that waits for a line,
// whose refusals are said in the answering app's language.
func (s *Service) answerNodeCard(ctx context.Context, card *cardbook.Card, ix proto.Interaction, r proto.Resolution) error {
	err := codexq.AnswerLocal(ctx, ix, r, codexAnswerTimeout, codexAskedAgain, codexCard{s, card, ix, ix.MachineID})
	if proto.IsCommandInputCard(ix) {
		return commandInputError(err)
	}
	return err
}

func (c codexCard) OnDismiss(ctx context.Context) {
	c.s.fleet.cards.ForgetAnnounced(c.ix.ID)
	c.s.cardBurstTracker().ResetPattern(c.s.cardBurstScope(ctx, c.ix), c.ix)
}

func (c codexCard) MarkEnded(ended time.Time) { c.s.fleet.cards.NoteEnded(c.p, ended) }

func (c codexCard) Reopen() {
	if c.s.fleet.cards.Reopen(c.p) {
		c.s.show(c.ix)
	}
}
