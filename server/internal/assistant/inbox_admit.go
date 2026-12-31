package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/i18n"
)

// New items of a plugin's connector enter the inbox triaged (#1644): a collection keeps the items it starts aside
// (the ledger's round), and after the round the model is asked about a plugin connector's ones, in the background; only the
// ones that have a tier are listed and stored: the model's, or when it can't sort them their fallback tier (FYI for one
// without, if the owner switched triage off). One with no tier is not written at all (no hidden rows): its connector
// answers Collect from its memory and the hub hands it back next round, so it comes in once the model works again.
// Meanwhile GET /api/v1/inbox says how many wait and why (triage). The hub's own sources (mail, its connectors, a
// built-in plugin's) go in at once, as they always did, and are triaged afterwards (triageInbox).

// Bounds of one admission: new items start within admitWindow, each gets admitTimeout; the ones not started by then
// wait for the next round (asked for right away when this one got anywhere). Variables for tests.
var (
	admitWindow  = 20 * time.Second
	admitTimeout = 30 * time.Second
)

// admitInbox triages a round's new plugin items in the background, one admission at a time: a round that comes
// while one runs drops its own (they come back next round) and leaves the held-back counts as they are.
func (s *Service) admitInbox(ctx context.Context, batch *ledger.Round, todo []ledger.Ref) {
	b := &s.inbox
	if !b.admitting.TryLock() {
		return
	}
	if len(todo) == 0 {
		changed, _ := b.sorter.HoldBack(batch, nil)
		b.admitting.Unlock()
		if changed {
			s.inboxChanged(ctx, nil) // the triage status moved: the apps' banner follows
		}
		return
	}
	ctx = context.WithoutCancel(ctx) // the round (a pull to refresh) does not wait for it
	go func() {
		defer b.admitting.Unlock()
		s.admit(ctx, batch, todo)
	}()
}

// admit asks the model about a round's new items and lets in the ones that got a tier (assist.Sorter.Admit).
func (s *Service) admit(ctx context.Context, batch *ledger.Round, todo []ledger.Ref) {
	b := &s.inbox
	verdicts := make([]assist.Verdict, len(todo))
	window, stop := context.WithTimeout(ctx, admitWindow)
	defer stop()
	triageCtx := context.WithValue(ctx, triageMemoryKey{}, s.turnExtensionMemoryBatch(window))
	sem := make(chan struct{}, triageConcurrency)
	var wg sync.WaitGroup
	for i, r := range todo {
		if state, why, held := b.pace.AdmitHeld(r.ID(), triagepace.Now()); held && inboxTriageEnabledOf(s.settings(ctx)) { // its failed asks' backoff (triagepace); none with triage off
			verdicts[i] = assist.NoVerdict(state, why, nil)
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-window.Done():
		}
		if window.Err() != nil {
			for j := i; j < len(todo); j++ {
				verdicts[j] = assist.NoVerdict(assist.Behind, i18n.T(s.lang(ctx), "assistant-inbox_admit.behind"), nil)
			}
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_, verdicts[i] = s.askTriage(triageCtx, r, admitTimeout)
		}()
	}
	wg.Wait()

	rc := s.inbox.sources.EntityReconContext(ctx)
	s.inbox.SyncRuleVisibility(ctx)
	a := b.sorter.Admit(batch, todo, verdicts, rc)
	for _, line := range a.News() {
		s.logf("%s", line)
	}
	in := a.Writes()
	failed := s.inbox.SaveWrites(ctx, in, "its admission")
	// Triage may have used a model, but this evidence projection itself starts no model, Agent turn or supervision signal.
	s.observeCriterionInboxEvents(ctx, s.inbox.SavedItems(ledger.RefsOf(in), failed))
	if a.HeldChanged() && len(in) == 0 {
		s.inboxChanged(ctx, nil) // nothing came in, but the triage status moved (saveInbox tells otherwise)
	}
	came := len(in) - len(failed) // stored; while rows fail, a kick would only triage the undone ones again
	if came > 0 {
		s.handInbox(ctx) // a new "Needs you" may be the AI twin's
	}
	if a.Behind() && came > 0 {
		// More to sort, and the model is getting through them: the next round comes now.
		if err := s.appCall(ctx, AppInbox, inboxKick, map[string]any{}, nil); err != nil {
			s.logf("inbox: ask for the next round: %v", err)
		}
	}
}

func (s *Service) inboxTriage() assist.TriageStatus {
	return s.inbox.sorter.TriageStatus(s.lang(context.Background()))
}
