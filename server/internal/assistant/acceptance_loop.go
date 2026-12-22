package assistant

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
)

// acceptMorningHour is the fallback hour when the morning briefing routine is off or absent.
const acceptMorningHour = 9

// acceptLoop retries acceptance cards and handles due decisions and held-task deploys.
func (s *Service) acceptLoop(ctx context.Context) {
	tick := time.NewTicker(cmp.Or(s.tasks.timings.AcceptTick, 10*time.Minute))
	defer tick.Stop()
	due := time.NewTicker(decisionSweepEvery) // decisions past their deadline (decision_deadline.go)
	defer due.Stop()
	// The held tasks' deploys, every minute (cheap: the hub's health; GitHub only once the hub's commit changed).
	deploys := time.NewTicker(cmp.Or(s.tasks.timings.DeployTick, time.Minute))
	defer deploys.Stop()
	if !s.hello(ctx).Assistant.DRQuarantine {
		s.verifySupervisedAsks(ctx) // the asks its supervisor passed while this hub was older (#3240)
		s.replayPendingDecisionAnswers(ctx, 2*decisionSweepEvery)
	}
	go lifecycle.RunRootLoop(ctx, s.store(), func(ctx context.Context) bool { return s.hello(ctx).Assistant.Standby }, s.askTodoDecided, s.logf,
		lifecycle.WithReconciler(s.reconciler().Reconcile))
	for {
		select {
		case <-ctx.Done():
			return
		case <-due.C:
			if !s.hello(ctx).Assistant.DRQuarantine {
				s.goSweepDecisionDeadlines(time.Now())
				s.replayPendingDecisionAnswers(ctx, 2*decisionSweepEvery) // and tells the hub how the last ones went (#25289)
			}
		case <-deploys.C:
			if !s.hello(ctx).Assistant.DRQuarantine {
				s.sweepDeploys(time.Now()) // held tasks whose deploy landed (deploy_check.go)
			}
		case <-tick.C:
			if s.hello(ctx).Assistant.DRQuarantine {
				continue
			}
			s.retireOpenPlans(ctx, "")
			if st, ok := s.store().(interface{ ExpirePromiseReceipts(context.Context) error }); ok && st.ExpirePromiseReceipts(ctx) != nil {
				s.logf("promise check: expiry sweep unavailable")
			}
			now := time.Now()
			s.verifySupervisedAsks(ctx)
			s.retryAcceptance(now)
			s.remindAcceptance(now)
			s.reportCardLedger(ctx, now) // yesterday's pushes to the owner, told to the main conversation once (card_layers.go)
		}
	}
}

func (s *Service) reconciler() *reconcile.Reconciler {
	return reconcile.NewRoot(s.store(), s.reconcileSnapshot, func(ctx context.Context, id, reason string, work time.Time, guard db.TodoProtectionGuard) (bool, error) {
		return s.autoDoneTodoWithGuard(ctx, id, reason, work, guard)
	}, s.devs)
}

// reconcileSnapshot only copies existing state. Merge/dedup and every close/protection decision live in reconcile.
func (s *Service) reconcileSnapshot(ctx context.Context, row db.TodoRow) (reconcile.Snapshot, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return reconcile.Snapshot{}, err
	}
	t, ok := s.todoNow(row.ID)
	if !ok {
		return reconcile.Snapshot{}, db.ErrTodoNotFound
	}
	out := reconcile.Snapshot{LifecycleProtected: row.LifecycleProtected}
	if v := t.Supervision; v != nil {
		out.ReviewState = assistantwire.ReconcileReviewState(v.State)
		out.UnverifiedCriteria = len(v.Criteria) != len(v.DoneWhen) || slices.ContainsFunc(v.Criteria, func(c db.TodoCriterion) bool {
			return c.State != "met" || slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
		})
	}
	ask, readable, ok := s.askCopyReadable(row.ID)
	if !readable {
		return reconcile.Snapshot{}, errAcceptStore
	}
	out.WhyOwner = ask.WhyOwner
	out.PendingAccept = ok && ask.AcceptedAt.IsZero()
	out.OutsidePending = ok && ask.OutsideID != "" && ask.AcceptedAt.IsZero() && ask.WithdrawnAt.IsZero()
	s.todos.mu.RLock()
	for id := range s.todos.childrenByTodo[row.ID] {
		if child := s.todos.todos[id]; child != nil && child.DoneAt == nil {
			out.OpenChildren = true
			break
		}
	}
	s.todos.mu.RUnlock()
	statuses := slices.Clone(t.OtherPRs)
	if t.PRStatus != nil {
		statuses = append(statuses, *t.PRStatus)
	}
	for _, status := range statuses {
		out.PR = append(out.PR, reconcile.PRFact{URL: status.URL, State: assistantwire.ReconcilePRState(status.State), Merged: status.State == "merged", ObservedAt: status.CheckedAt})
	}
	for _, ref := range append(slices.Clone(t.PRs), t.PRURL) {
		fact := reconcile.PRFact{URL: ref}
		if cached, found := s.blockerReconcile.prs.lookup(normalizeTodoBlockerPRRef(ref), time.Now()); found {
			fact.State, fact.Merged, fact.ObservedAt = assistantwire.ReconcilePRState(cached.State), cached.merged(), cached.CheckedAt
		}
		out.PR = append(out.PR, fact)
	}
	return out, nil
}

// ReconcileExternalAttestation is the generic internal adapter seam; the server reads the policy, not the caller.
func (s *Service) ReconcileExternalAttestation(ctx context.Context, in reconcile.ExternalAttestation) (*reconcile.Proposal, error) {
	mode, auto, err := lifecycle.ReadReconcilePolicy(ctx, s.store())
	if err != nil {
		return nil, err
	}
	return s.reconciler().ExternalAttestation(ctx, mode, auto, in)
}

func (s *Service) reportTodoRecipientInvalid(ctx context.Context, todoID string, code int) {
	mode, _, err := lifecycle.ReadReconcilePolicy(ctx, s.store())
	if err == nil {
		err = s.reconciler().RecipientInvalid(ctx, todoID, mode, code)
	}
	if err != nil {
		s.logf("todo %s: recipient_invalid report: %v", todoID, err)
	}
}

// retryAcceptance posts unanswered ask cards and daily reminders. Save failures wait for the next tick; stale, ended,
// offline, quiet-held or expired rounds gain no card, and the existing round keys prevent duplicate sends.
func (s *Service) retryAcceptance(now time.Time) {
	s.tasks.turns.judging.RunTimeout(context.Background(), "", time.Minute, func(ctx context.Context) {
		b := &s.accept
		b.mu.Lock()
		if !s.loadAcceptLocked(ctx) {
			b.mu.Unlock()
			return
		}
		var due []string
		seen := map[string]time.Time{} // each due ask's AskedAt: the round the sweep judges
		for id, a := range b.asks {
			if acceptCardDue(a) {
				due = append(due, id)
				seen[id] = a.AskedAt
			}
		}
		b.mu.Unlock()
		if len(due) == 0 {
			return // nothing waits: the bot's status is not even asked for
		}
		slices.Sort(due)
		st, stErr := s.chat().Status(ctx)
		quiet, policy := s.quietModeOn(ctx), s.settings(ctx).OrchestrationPolicy
		quietHolds := func(a *acceptAsk) bool { return quiet && !decideAsk(a) } // as quietHoldsAsk, read once for the sweep
		for _, id := range due {
			t, ok := s.todoNow(id)
			if f := s.acceptSweepHook; f != nil {
				f(id)
			}
			b.mu.Lock()
			a := b.asks[id]
			if !acceptCardDue(a) || !a.AskedAt.Equal(seen[id]) {
				// Gone, passed, or a new round asked while the book was unlocked (the todo read is from before it).
				b.mu.Unlock()
				continue
			}
			if ok && ownerDecisionReturned(t.Supervision) {
				// The stored round stays as facts for the supervisor, but no new card goes out until it is re-issued.
				b.mu.Unlock()
				continue
			}
			if !ok || acceptAskEndedForPolicy(a, t, policy) || acceptAskStale(a, t) {
				// Gone, ended, or stale: drop without posting (as remindAcceptance does).
				delete(b.asks, id)
				s.saveAcceptLocked(ctx)
				b.mu.Unlock()
				s.boardChanged()
				continue
			}
			late := now.Sub(maxTime(a.AskedAt, a.PushedAt)) > acceptPostWindow // PushedAt: held for a briefing first (decision_wait.go)
			if late || stErr == nil && !(st.Ready && st.Features.Reports) || quietHolds(a) {
				if late {
					s.logf("task %s: acceptance: its card did not go out within %v: kept without one", id, acceptPostWindow)
				}
				a.NoCard = true
				s.saveAcceptLocked(ctx)
				b.mu.Unlock()
				continue
			}
			if stErr != nil {
				b.mu.Unlock()
				continue
			}
			if err := s.saveAcceptErrLocked(ctx); err != nil {
				// An initial conclusion save may have failed: never send its key from memory alone.
				b.mu.Unlock()
				s.logf("task %s: acceptance: save before retry: %v", id, err)
				continue
			}
			cp := copyAcceptAsk(a)
			b.mu.Unlock()
			s.prepareDecisionTodoImages(t, &cp)
			visualUpdated := s.prepareVisualEvidence(ctx, t, &cp)
			mid, err := s.chat().Post(ctx, larkhost.Target{}, "", s.acceptCard(ctx, t, cp, false), askSummary(s.botLang(ctx), &cp), acceptCardKey(id, cp.AskedAt))
			if err != nil {
				if visualUpdated {
					// Persist newly uploaded img_keys even when card post fails transiently so the
					// next retry tick reuses them instead of re-uploading to Feishu.
					b.mu.Lock()
					if cur := b.asks[id]; cur != nil && cur.AskedAt.Equal(cp.AskedAt) {
						cur.VisualEvidence = cp.VisualEvidence.Clone()
						s.saveAcceptLocked(ctx)
					}
					b.mu.Unlock()
				}
				s.logf("task %s: acceptance: %v (tried again on the next tick)", id, err)
				continue
			}
			b.mu.Lock()
			var done *acceptAsk
			if a := b.asks[id]; a != nil && a.AskedAt.Equal(cp.AskedAt) {
				if visualUpdated {
					a.VisualEvidence = cp.VisualEvidence.Clone()
				}
				a.MessageID, a.Messages = mid, append(a.Messages, mid)
				if cp.AcceptedAt.IsZero() && !a.AcceptedAt.IsZero() {
					c := copyAcceptAsk(a) // passed while the card went out: it says so too (one passed before says so already)
					done = &c
				}
			} else if a != nil {
				// Another round asks now (the todo reopened and deployed again meanwhile): this card is an earlier round's.
				a.Earlier = lastOf(append(slices.Clone(a.Earlier), mid), acceptEarlierMost)
			}
			s.saveAcceptLocked(ctx)
			b.mu.Unlock()
			if done != nil {
				if err := s.chat().UpdateCard(ctx, mid, s.acceptCard(ctx, t, *done, false)); err != nil {
					s.tasks.turns.judging.LogErr(err, s.logf, "task %s: acceptance card: %v", id)
				}
			}
		}
	})
}

func acceptReminderDue(a *acceptAsk, today time.Time) bool {
	return a != nil && a.MessageID != "" && !a.Conclusion && a.AcceptedAt.IsZero() && a.AskedAt.Before(today) && a.RemindedAt.Before(today)
}

func (s *Service) remindAcceptance(now time.Time) {
	s.tasks.turns.judging.RunTimeout(context.Background(), "", time.Minute, func(ctx context.Context) {
		loc := s.location(ctx)
		local := now.In(loc)
		hh, mm := s.briefingClock(ctx)
		if local.Hour()*60+local.Minute() < hh*60+mm+s.briefingGrace(ctx, local, hh*60+mm) {
			return
		}
		today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		b := &s.accept
		b.mu.Lock()
		if !s.loadAcceptLocked(ctx) {
			b.mu.Unlock()
			return
		}
		var due []string
		seen := map[string]time.Time{} // each due card's AskedAt: the round the sweep judges
		for id, a := range b.asks {
			// A card again only for an ask that has a card; a card-less one (NoCard) is listed by the briefing and the board,
			// and so is a conclusion: it was pushed once, and the next pushes are the briefing's (#1226).
			if acceptReminderDue(a, today) {
				due = append(due, id)
				seen[id] = a.AskedAt
			}
		}
		b.mu.Unlock()
		if len(due) == 0 {
			return
		}
		if f, ready := s.chat().Features(ctx); !ready || !f.Reports {
			return
		}
		if s.quietModeOn(ctx) {
			// low-distraction mode: no morning card again; the briefing lists what still waits to be verified (snapshotUnaccepted).
			s.logf("acceptance reminders: low-distraction mode, %d left to the briefing without a card", len(due))
			return
		}
		policy := s.settings(ctx).OrchestrationPolicy
		slices.Sort(due)
		for _, id := range due {
			t, ok := s.todoNow(id)
			if f := s.acceptSweepHook; f != nil {
				f(id)
			}
			b.mu.Lock()
			a := b.asks[id]
			if !acceptReminderDue(a, today) || !a.AskedAt.Equal(seen[id]) {
				// Gone, already answered/reminded, or a new round asked while the book was unlocked: not this card.
				b.mu.Unlock()
				continue
			}
			if !ok || acceptAskEndedForPolicy(a, t, policy) || acceptAskStale(a, t) {
				// Gone, ended, or stale: stop asking and drop it.
				delete(b.asks, id)
				s.saveAcceptLocked(ctx)
				b.mu.Unlock()
				s.boardChanged()
				continue
			}
			cp := copyAcceptAsk(a)
			b.mu.Unlock()
			mid, err := s.chat().Post(ctx, larkhost.Target{}, "", s.acceptCard(ctx, t, cp, true), cp.Changed, "")
			if err != nil {
				s.logf("task %s: acceptance reminder: %v", id, err)
				return
			}
			b.mu.Lock()
			var done *acceptAsk
			if a := b.asks[id]; a != nil && a.AskedAt.Equal(cp.AskedAt) {
				a.RemindedAt = now.UTC()
				a.Messages = append(a.Messages, mid)
				if !a.AcceptedAt.IsZero() {
					c := copyAcceptAsk(a) // passed while the reminder went out: that card says so too
					done = &c
				}
				s.saveAcceptLocked(ctx)
			} else if a != nil {
				// Another round asks now (the todo reopened and deployed again meanwhile): this card is an earlier round's.
				a.Earlier = lastOf(append(slices.Clone(a.Earlier), mid), acceptEarlierMost)
				s.saveAcceptLocked(ctx)
			}
			b.mu.Unlock()
			if done != nil {
				if err := s.chat().UpdateCard(ctx, mid, s.acceptCard(ctx, t, *done, false)); err != nil {
					s.tasks.turns.judging.LogErr(err, s.logf, "task %s: acceptance card: %v", id)
				}
			}
		}
	})
}

// briefingClock is when the morning briefing goes out (the enabled "Morning briefing" routine's time), else acceptMorningHour: the
// reminders come with it, and the briefing lists what waits (snapshotUnaccepted).
func (s *Service) briefingClock(ctx context.Context) (int, int) {
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return acceptMorningHour, 0
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.ID != "morning" || !t.Enabled || t.Repeat != schedule.RepeatDaily {
			continue
		}
		if m := schedule.Hhmm.FindStringSubmatch(t.Time); m != nil {
			hh, _ := strconv.Atoi(m[1])
			mm, _ := strconv.Atoi(m[2])
			return hh, mm
		}
	}
	return acceptMorningHour, 0
}

// snapshotUnaccepted are the deployed tasks still waiting for the user to check them, oldest first, and how many there
// are (the snapshot's "waiting for the user to verify", which the morning briefing brings up; scopeSnapshot shows a
// conversation the oldest snapshotAcceptLimit of its own).
func (s *Service) snapshotUnaccepted(ctx context.Context, loc *time.Location) ([]prompts.SnapshotAccept, int) {
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return nil, 0
	}
	type ask struct {
		id string
		a  acceptAsk
	}
	var list []ask
	for id, a := range b.asks {
		if !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() { // asked (a claim still going out has no time), card or not
			list = append(list, ask{id, *a})
		}
	}
	b.mu.Unlock()
	policy := s.settings(ctx).OrchestrationPolicy
	sort.Slice(list, func(i, j int) bool { return list[i].a.AskedAt.Before(list[j].a.AskedAt) })
	var out []prompts.SnapshotAccept
	var ended []ask
	total := 0
	for _, x := range list {
		t, ok := s.todoNow(x.id)
		if f := s.acceptSweepHook; f != nil {
			f(x.id)
		}
		if !ok {
			continue
		}
		if !x.a.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
			continue // back with the supervisor: keep the stored facts, but do not present them to the owner again
		}
		if acceptAskEndedForPolicy(&x.a, t, policy) || acceptAskStale(&x.a, t) {
			ended = append(ended, x) // closed by the owner or a review, or asked before the todo's latest reopen
			continue
		}
		total++
		out = append(out, prompts.SnapshotAccept{Title: clip(oneLine(t.Title), 40), Verdict: clip(oneLine(verdictText(s.botLang(ctx), &x.a, currentDelivery(t))), 120),
			Changed: x.a.Changed, Link: x.a.Link, Since: x.a.AskedAt.In(loc), Owner: todoOwner(t)})
	}
	if len(ended) > 0 {
		b.mu.Lock()
		removed := false
		for _, x := range ended {
			// Only the card judged: a new round asked while the book was unlocked has another AskedAt and stays.
			if cur := b.asks[x.id]; cur != nil && cur.AskedAt.Equal(x.a.AskedAt) {
				delete(b.asks, x.id)
				removed = true
			}
		}
		if removed {
			s.saveAcceptLocked(ctx)
		}
		b.mu.Unlock()
	}
	return out, total
}
