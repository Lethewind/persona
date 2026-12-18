//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A finished, supervised task whose supervisor asked the owner to review or decide only in chat — with no
// needs_user conclusion, user_check ask, ask_user card or pending worker interaction — must not stay silent: after
// the settle time the watch hands it back to its supervisor once, naming the card to open (#12648).
func TestReviewCardlessWaitGoesBackOnce(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s) // until its message is let go below: the watches' claim stays pending to be read
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了，你看下要不要这样发布。")
	if got := todoNow(s, todo.ID).Supervision.State; got != reviewPending {
		t.Fatalf("state = %q, want pending_review", got)
	}
	// Inside the settle window: nothing yet.
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle-time.Minute))
	failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "a card-less review was handed back inside the settle window")
	before := len(f.notices())
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("a card-less review was not handed back: %v", pendingKinds(s, todo.ID))
	}
	cur := todoNow(s, todo.ID)
	failSupervisionIf(t, cur.Supervision.CardlessToldAt == nil, "the hand-back was not kept on the ledger round")
	setSuperviseTimings(s, shortSuperviseTimings) // the message goes out now, at the test's usual pace
	releaseDigest(s)
	waitFor(t, "the card-less message", func() bool { return len(f.notices()) > before })
	n := f.notices()[before]
	for _, want := range []string{"signal=cardless_wait", "没有任何卡片", "needs_user"} {
		if !strings.Contains(n, want) {
			t.Errorf("message lacks %q:\n%s", want, n)
		}
	}
	forgetSignals(t, s)
	// The same review round is never handed back again, however many passes pass.
	s.superviseWatch(ctx, time.Now().Add(2*time.Hour))
	s.superviseWatch(ctx, time.Now().Add(48*time.Hour))
	failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "the same review round was handed back twice")
}

// A worker that still holds a card the owner can answer is not card-less.
func TestReviewCardlessWaitSkipsPendingCard(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	// The worker comes back with a question of its own: a real pending interaction stands for the owner.
	agentTurn(s, f, proto.StatusBlocked, "选哪个方案？", 1)
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("a task whose worker has a pending card is not card-less: %v", pendingKinds(s, todo.ID))
	}
}

// An open acceptance/conclusion ask already gives the owner something to answer.
func TestReviewCardlessWaitSkipsOpenAsk(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	// In the fake hub the bot card send fails, but the ask is still kept in the acceptance book (as the undecidable
	// tests rely on): the book is what the backstop reads.
	s.askConclusion(ctx, todoNow(s, todo.ID), conclusionInput{Outcome: outcomeDecide, Reason: "要不要发布", Recommend: "发布"})
	if a := askOf(s, todo.ID); a == nil {
		t.Fatal("the conclusion ask was not kept")
	}
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("a task with an open ask is not card-less: %v", pendingKinds(s, todo.ID))
	}
}

// A new review round clears the round marker, so a card-less wait in the new round is told again.
func TestReviewCardlessWaitRearmsOnNewRound(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("first round not handed back: %v", pendingKinds(s, todo.ID))
	}
	// A rework leaves pending_review; the next done judgment starts a fresh review round.
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewRework, "note": "补上错误处理"}); err != nil {
		t.Fatal(err)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.CardlessToldAt != nil || cur.Supervision.State != reviewRework {
		t.Fatalf("the marker was not cleared when the round ended: %+v", cur.Supervision)
	}
	forgetSignals(t, s)
	holdDigest(s)
	waitsForReview(t, s, f, todo.ID, "补上了，再看。")
	cur := todoNow(s, todo.ID)
	if cur.Supervision.State != reviewPending || cur.Supervision.CardlessToldAt != nil {
		t.Fatalf("the new round did not start clean: %+v", cur.Supervision)
	}
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("the new card-less round was not handed back: %v", pendingKinds(s, todo.ID))
	}
}

// The round marker survives a manager restart on a Postgres-backed service, so the same round is not told twice.
func TestReviewCardlessWaitSurvivesRestart(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	quietDigest(s) // until the claim is let go below: the watch's claim stays pending to be read
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("card-less review not handed back: %v", pendingKinds(s, todo.ID))
	}
	setSuperviseTimings(s, shortSuperviseTimings)
	// The digest removes its in-memory batch before the send and its durable ACK.
	// This restart follows delivery. A claim still in Postgres belongs to crash recovery.
	releaseDigest(s)
	waitFor(t, "the cardless hand-back to be delivered and acknowledged", func() bool {
		_, pending := storedSupervisePending(t, s)[todo.ID+"|"+sigCardlessWait]
		return cardlessNotices(f) > 0 && !pending
	})
	stopCardlessManager(s)
	if n := cardlessNotices(f); n != 1 {
		t.Fatalf("the old manager delivered %d card-less hand-backs, want one", n)
	}
	again, nextHub := restartedOn(t, database)
	t.Cleanup(func() { stopCardlessManager(again) })
	quietDigest(again)
	holdDigest(again)
	requireSupervisionOK(t, again.ensureTodosLoaded(ctx))
	cur := todoNow(again, todo.ID)
	if cur.Supervision.CardlessToldAt == nil || cur.Supervision.State != reviewPending {
		t.Fatalf("the marker did not survive the restart: %+v", cur.Supervision)
	}
	again.superviseWatch(ctx, time.Now().Add(2*time.Hour))
	failSupervisionIf(t, slices.Contains(pendingKinds(again, todo.ID), sigCardlessWait), "a restart reissued the same card-less hand-back")
	flushCardlessClaim(again)
	if n := cardlessNotices(nextHub); n != 0 {
		t.Fatalf("the restarted manager delivered %d duplicate card-less hand-backs", n)
	}
}

// cardlessWorkersStopped judges only the sessions it is given: a worker still working or starting keeps the review
// live, a worker holding a card stands for the owner, and only fully stopped, card-less sessions count as settled.
func TestCardlessWorkersStopped(t *testing.T) {
	stopped := proto.Session{SessionID: "s1", State: "idle"}
	if !cardlessWorkersStopped([]proto.Session{stopped}) {
		t.Error("an idle, card-less worker should count as stopped")
	}
	if cardlessWorkersStopped([]proto.Session{stopped, {SessionID: "s2", State: proto.StateWorking}}) {
		t.Error("a still-working worker should keep the review live")
	}
	if cardlessWorkersStopped([]proto.Session{stopped, {SessionID: "s3", Starting: true}}) {
		t.Error("a starting worker should keep the review live")
	}
	if cardlessWorkersStopped([]proto.Session{stopped, {SessionID: "s4", State: proto.StateNeedsYou}}) {
		t.Error("a worker holding an owner card means the review is not card-less")
	}
	if cardlessWorkersStopped([]proto.Session{stopped, {SessionID: "s5", PendingInteractions: 1}}) {
		t.Error("a worker with a pending interaction means the review is not card-less")
	}
}

func TestOwnerWaitCardlessSupervisionGoesBackOnce(t *testing.T) {
	for _, state := range []string{"", reviewRework} {
		t.Run(cmp.Or(state, "going_on"), func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			quietDigest(s)
			holdDigest(s)
			ctx := context.Background()
			stopOnOwner(t, s, f, todo.ID)
			if state != "" {
				if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
					v.State = state
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			wait := todoNow(s, todo.ID).Supervision.Waits
			s.superviseWatch(ctx, wait.At.Add(cardlessSettle-time.Minute))
			failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "an owner wait was handed back inside the settle window")
			before := cardlessNotices(f)
			s.superviseWatch(ctx, wait.At.Add(cardlessSettle+time.Minute))
			g := pendingCardlessSignal(t, s, todo.ID)
			if !strings.HasPrefix(g.Key, "cardless-wait@") {
				t.Fatalf("owner-wait claim key = %q, want cardless-wait@", g.Key)
			}
			cur := todoNow(s, todo.ID).Supervision
			if cur.Waits == nil || cur.Waits.CardlessToldAt == nil {
				t.Fatalf("owner wait was not stamped: %+v", cur.Waits)
			}
			failSupervisionIf(t, cur.CardlessToldAt != nil, "owner-wait supervision changed the pending-review round marker")
			setSuperviseTimings(s, shortSuperviseTimings)
			releaseDigest(s)
			waitFor(t, "the owner-wait card-less message", func() bool { return cardlessNotices(f) > before })
			var notice string
			for _, n := range f.notices() {
				if strings.Contains(n, "signal=cardless_wait") {
					notice = n
				}
			}
			failSupervisionIf(t, !strings.Contains(notice, "两版草稿等用户挑一版再发"), "the delivered notice lacks the owner-wait reason:\n%s", notice)
			forgetSignals(t, s)
			s.superviseWatch(ctx, wait.At.Add(48*time.Hour))
			failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "the same owner wait was handed back twice")
		})
	}
}

func TestOwnerWaitCloneCopiesCardlessStampAndNotifiedAt(t *testing.T) {
	notified, told := time.Now().UTC(), time.Now().Add(time.Minute).UTC()
	wantNotified, wantTold := notified, told
	origNotified, origTold := notified, told
	v := &Supervision{Waits: &OwnerWait{NotifiedAt: &origNotified, CardlessToldAt: &origTold}}
	clone := v.clone()
	failSupervisionIf(t, clone.Waits.NotifiedAt == v.Waits.NotifiedAt || clone.Waits.CardlessToldAt == v.Waits.CardlessToldAt, "cloning an owner wait aliased one of its timestamp pointers")
	*clone.Waits.NotifiedAt = clone.Waits.NotifiedAt.Add(time.Hour)
	*clone.Waits.CardlessToldAt = clone.Waits.CardlessToldAt.Add(time.Hour)
	failSupervisionIf(t, !v.Waits.NotifiedAt.Equal(wantNotified) || !v.Waits.CardlessToldAt.Equal(wantTold), "cloning an owner wait shared one of its timestamps")
}

func TestOwnerWaitCardlessSupervisionGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(context.Context, *Service, *fakeHub, Todo)
		at   func(Todo) time.Time
	}{
		{name: "inside_settle", at: func(t Todo) time.Time { return t.Supervision.Waits.At.Add(cardlessSettle - time.Minute) }},
		{name: "needs_user", at: pastOwnerWait, edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewNeedsUser; return true }); err != nil {
				t.Error(err)
			}
		}},
		{name: "parked", at: pastOwnerWait, edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
				v.State = reviewParked
				v.Reviews = append(v.Reviews, TaskReview{Verdict: reviewParked, At: time.Now().UTC(), Until: time.Now().Add(time.Hour).UTC()})
				return true
			}); err != nil {
				t.Error(err)
			}
		}},
		{name: "open_ask", at: pastOwnerWait, edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			s.askConclusion(ctx, todoNow(s, todo.ID), conclusionInput{Outcome: outcomeDecide, Reason: "要不要发布", Recommend: "发布"})
		}},
		{name: "worker_working", at: pastOwnerWait, edit: func(_ context.Context, _ *Service, f *fakeHub, _ Todo) {
			f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking})
		}},
		{name: "worker_needs_user", at: pastOwnerWait, edit: func(_ context.Context, _ *Service, f *fakeHub, _ Todo) {
			f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", State: proto.StateNeedsYou, PendingInteractions: 1})
		}},
		{name: "worker_unreachable", at: pastOwnerWait, edit: func(_ context.Context, _ *Service, f *fakeHub, _ Todo) {
			f.mu.Lock()
			f.sessionsFail["box"] = 100
			f.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			quietDigest(s)
			holdDigest(s)
			stopOnOwner(t, s, f, todo.ID)
			if tc.edit != nil {
				tc.edit(context.Background(), s, f, todoNow(s, todo.ID))
			}
			s.superviseWatch(context.Background(), tc.at(todoNow(s, todo.ID)))
			failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "a guarded owner wait was handed back")
			if w := todoNow(s, todo.ID).Supervision.Waits; w != nil && w.CardlessToldAt != nil {
				t.Fatalf("a guarded owner wait was stamped: %+v", w)
			}
		})
	}
}

func pastOwnerWait(t Todo) time.Time {
	return t.Supervision.Waits.At.Add(cardlessSettle + time.Minute)
}

func TestOwnerWaitCardlessSupervisionWaitsForStop(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	stopOnOwner(t, s, f, todo.ID)
	s.markReporter(ctx, "box", todo.Origin)
	s.setReporterStopped(ctx, todo.Origin, "app")
	wait := todoNow(s, todo.ID).Supervision.Waits
	s.superviseWatch(ctx, wait.At.Add(cardlessSettle+time.Minute))
	if slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) || todoNow(s, todo.ID).Supervision.Waits.CardlessToldAt != nil {
		t.Fatal("an owner wait was handed back while its conversation was stopped")
	}
	s.setReporterStopped(ctx, todo.Origin, "")
	s.superviseWatch(ctx, wait.At.Add(cardlessSettle+2*time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("the owner wait was not handed back after /stop was lifted: %v", pendingKinds(s, todo.ID))
	}
	failSupervisionIf(t, todoNow(s, todo.ID).Supervision.Waits.CardlessToldAt == nil, "the recovered owner wait was not stamped")
}

func TestOwnerWaitCardlessDigestDropsStaleClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(context.Context, *Service, *fakeHub, Todo)
	}{
		{name: "worker_resumes", edit: func(_ context.Context, _ *Service, f *fakeHub, _ Todo) {
			f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking})
		}},
		{name: "open_ask", edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			s.askConclusion(ctx, todoNow(s, todo.ID), conclusionInput{Outcome: outcomeDecide, Reason: "要不要发布", Recommend: "发布"})
		}},
		{name: "wait_cleared", edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Waits = nil; return true }); err != nil {
				t.Error(err)
			}
		}},
		{name: "reviewed", edit: func(ctx context.Context, s *Service, _ *fakeHub, todo Todo) {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewNeedsUser; return true }); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			quietDigest(s)
			holdDigest(s)
			ctx := context.Background()
			stopOnOwner(t, s, f, todo.ID)
			wait := todoNow(s, todo.ID).Supervision.Waits
			s.superviseWatch(ctx, wait.At.Add(cardlessSettle+time.Minute))
			g := pendingCardlessSignal(t, s, todo.ID)
			if _, ok := s.digestEntry(ctx, g, ""); !ok {
				t.Fatal("the owner-wait entry did not render while the claim held")
			}
			tc.edit(ctx, s, f, todoNow(s, todo.ID))
			if _, ok := s.digestEntry(ctx, g, ""); ok {
				t.Fatal("a stale owner-wait entry rendered")
			}
		})
	}
}

// rearmDigest puts s back on the short timings and arms the digest timer for what is pending, as queueing an
// immediate signal does, under the same locks as setSuperviseTimings: the real timer runs again from here.
func rearmDigest(s *Service) {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.superviseTimes = shortSuperviseTimings
	s.scheduleDigestLocked(time.Now())
}

// pendingCardlessSignal reads the pending claim. On a service with a store it reads the outbox (the relay state's
// supervise_pending, which is what is persisted), as supervisePendingDurably does: a digest takes what it delivers out
// of the in-memory pending signals until it ends, while the outbox keeps the claim until its delivery is acknowledged,
// and the claim's digest timer stays on in some of these tests (#13877). A service with no store has no outbox; its
// tests here keep the digest quiet (quietDigest), so what is pending in memory is read.
func pendingCardlessSignal(t *testing.T, s *Service, id string) superviseSignal {
	t.Helper()
	key := id + "|" + sigCardlessWait
	var g superviseSignal
	var ok bool
	if s.store() != nil {
		r := &s.relays
		r.mu.Lock()
		if s.relayLocked(context.Background()) {
			g, ok = r.st.SupervisePending[key]
		}
		r.mu.Unlock()
	} else {
		b := &s.supervise
		b.mu.Lock()
		g, ok = b.pending[key]
		b.mu.Unlock()
	}
	failSupervisionIf(t, !ok, "no pending cardless signal for %s", id)
	return g
}

// A machine whose session list fails is not a stopped worker: the hand-back must wait for a reachable pass rather
// than spend the round's one notification (and its CardlessToldAt stamp) on an unknown state (#12648 P1).
func TestReviewCardlessWaitWaitsForAReachableWorker(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	f.sessionsFail["box"] = 100
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Hour))
	failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "the hand-back fired while the worker's machine was unreachable")
	failSupervisionIf(t, todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "the round marker was stamped on an unreachable worker")
	// Once the machine answers again, the same review round is handed back normally.
	f.sessionsFail["box"] = 0
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+2*time.Hour))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("the hand-back did not fire after the machine recovered: %v", pendingKinds(s, todo.ID))
	}
}

// A digest entry whose conditions changed while it queued is dropped: if an owner card (acceptance ask) appears after
// the marker was stamped, the stale "no card" entry must not render (#12648 P1).
func TestCardlessDigestDropsWhenACardAppears(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	g := pendingCardlessSignal(t, s, todo.ID)
	if _, ok := s.digestEntry(ctx, g, ""); !ok {
		t.Fatal("the card-less entry did not render while still card-less")
	}
	// An owner-answerable ask now stands; the same queued entry must be suppressed on the next render.
	s.askConclusion(ctx, todoNow(s, todo.ID), conclusionInput{Outcome: outcomeDecide, Reason: "要不要发布", Recommend: "发布"})
	failSupervisionIf(t, askOf(s, todo.ID) == nil, "the conclusion ask was not kept")
	if _, ok := s.digestEntry(ctx, g, ""); ok {
		t.Fatal("the stale card-less entry rendered after an owner card appeared")
	}
}

// A worker that goes back to work after the marker is stamped also invalidates the queued card-less entry. The
// session list is set directly so the ledger still reads pending_review (the snapshot window before
// supervisedWorking moves it): this exercises the digest's own worker revalidation rather than the state hold.
func TestCardlessDigestDropsWhenAWorkerResumes(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	g := pendingCardlessSignal(t, s, todo.ID)
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	if cur := todoNow(s, todo.ID).Supervision; cur.state(todoNow(s, todo.ID)) != reviewPending {
		t.Fatalf("the direct session edit must leave the ledger in pending_review: %+v", cur)
	}
	if _, ok := s.digestEntry(ctx, g, ""); ok {
		t.Fatal("the stale card-less entry rendered after its worker resumed")
	}
}

// A card-less review that comes due while its conversation is stopped (/stop, #3308) is not stamped as told, since
// signal drops it then: once the user speaks again it is handed back (#13415).
func TestReviewCardlessWaitUnderStopWaitsForTheUser(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了，你看下要不要这样发布。")
	s.markReporter(ctx, "box", todo.Origin)
	s.setReporterStopped(ctx, todo.Origin, "app")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	failSupervisionIf(t, todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "the round was stamped told while stopped, though nothing was queued")
	s.setReporterStopped(ctx, todo.Origin, "")
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+2*time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("not handed back once /stop was lifted: %v", pendingKinds(s, todo.ID))
	}
}

// A transient acceptance-book read failure is not proof that no owner card exists. The watch must not stamp the round
// or raise the hand-back while the ledger is unreadable, and a later pass after the book recovers still hands it back
// in the same review round (#12648 P1).
func TestReviewCardlessWaitHoldsWhenAcceptBookUnreadable(t *testing.T) {
	database := taskRecoveryDatabase(t)
	st := &acceptReadFailStore{Store: repositorystore.New(database)}
	s, f, todo := newSupervisedServiceOn(t, st)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.stopSuperviseTimers()
	// Force the next acceptance-book read to fail rather than report an empty map.
	st.fail.Store(true)
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Hour))
	failSupervisionIf(t, slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "the hand-back fired while the acceptance book was unreadable")
	failSupervisionIf(t, todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "the round marker was stamped while the acceptance book was unreadable")
	// Once the book reads again, the same review round is handed back normally.
	st.fail.Store(false)
	s.accept.mu.Lock()
	s.accept.loaded = false
	s.accept.mu.Unlock()
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+2*time.Hour))
	if !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatalf("the hand-back did not fire after the acceptance book recovered: %v", pendingKinds(s, todo.ID))
	}
}

// A card-less entry waiting in a queued digest must be restored for retry, not rendered or dropped, when the
// acceptance book becomes unreadable at delivery time; once it reads again the entry renders normally (#12648 P1).
func TestCardlessDigestRetriesWhenAcceptBookUnreadable(t *testing.T) {
	database := taskRecoveryDatabase(t)
	st := &acceptReadFailStore{Store: repositorystore.New(database)}
	s, f, todo := newSupervisedServiceOn(t, st)
	holdDigest(s)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "做完了。")
	s.stopSuperviseTimers()
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
	g := pendingCardlessSignal(t, s, todo.ID)
	if _, ok := s.digestEntry(ctx, g, ""); !ok {
		t.Fatal("the card-less entry did not render while the book was readable and card-less")
	}
	st.fail.Store(true)
	s.accept.mu.Lock()
	s.accept.loaded = false
	s.accept.mu.Unlock()
	failSupervisionIf(t, !s.cardlessDigestShouldRetry(g), "an unreadable acceptance book should mark the card-less entry for delivery retry")
	if _, ok, deferRetry := s.digestEntryChecked(ctx, g, ""); ok || !deferRetry {
		t.Fatalf("unreadable book: got ok=%v deferRetry=%v, want ok=false deferRetry=true", ok, deferRetry)
	}
	st.fail.Store(false)
	s.accept.mu.Lock()
	s.accept.loaded = false
	s.accept.mu.Unlock()
	failSupervisionIf(t, s.cardlessDigestShouldRetry(g), "a readable acceptance book must not mark the entry for retry")
	if _, ok := s.digestEntry(ctx, g, ""); !ok {
		t.Fatal("the card-less entry did not render after the acceptance book recovered")
	}
}

// acceptReadFailStore wraps a real store but fails reads of the acceptance book while fail is set, letting a test
// inject a transient ledger outage without losing the task_plan / supervision tables every other read needs.
type acceptReadFailStore struct {
	Store
	fail atomic.Bool
}

func (s *acceptReadFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == acceptanceKey && s.fail.Load() {
		return false, errors.New("synthetic acceptance store outage")
	}
	return s.Store.Setting(ctx, key, out)
}

func TestReportedOwnerWaitWithoutJudgeGetsCardlessBackstop(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint(pending), func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Waiting for the approval response.",
				"wait_state": assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser,
					Target: assistantwire.TaskWaitTarget{Ref: "Approval completed"}, Reason: "Confirm the external approval is effective"}})
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
				t.Fatal(err)
			}
			c.Status, c.State = proto.StatusDone, proto.StateIdle
			if pending {
				c.PendingInteractions = 1
			}
			f.setSessions(c.MachineID, c)
			lists := machineSessions{c.MachineID: {list: []proto.Session{c}}}
			s.signalCardlessWait(t.Context(), todoNow(s, task.ID), []proto.Session{c}, lists, now.Add(cardlessSettle+time.Second))
			got := todoNow(s, task.ID)
			if pending {
				failSupervisionIf(t, got.Supervision.Waits != nil, "an answerable worker card was duplicated")
				return
			}
			failSupervisionIf(t, got.Supervision.Waits == nil || !got.Supervision.Waits.Work.Equal(got.runtimeAt), "raw owner wait has no durable supervisor handoff")
			s.signalCardlessWait(t.Context(), got, []proto.Session{c}, lists, got.Supervision.Waits.At.Add(cardlessSettle+time.Second))
			failSupervisionIf(t, !slices.Contains(pendingKinds(s, task.ID), sigCardlessWait), "raw owner wait never reaches existing cardless backstop")
		})
	}
}

// cardlessClaimStore fails only the two durable writes of a card-less claim; all task setup uses real Postgres.
type cardlessClaimStore struct {
	DB                *db.DB
	mu                sync.Mutex
	failOutbox        bool
	failMarker        bool
	commitMarkerError bool
	afterOutbox       func()
}

func (s *cardlessClaimStore) checkOutboxWrite(key string, value any) (bool, error) {
	if key != relayKey {
		return false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	var state relayState
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	s.mu.Lock()
	fail := s.failOutbox
	s.mu.Unlock()
	cardless := false
	for _, g := range state.SupervisePending {
		if g.Kind == sigCardlessWait {
			cardless = true
			if fail {
				return false, errors.New("injected cardless outbox failure")
			}
		}
	}
	return cardless, nil
}

func (s *cardlessClaimStore) fireAfterOutbox(cardless bool) {
	if !cardless {
		return
	}
	s.mu.Lock()
	after := s.afterOutbox
	s.afterOutbox = nil
	s.mu.Unlock()
	if after != nil {
		after()
	}
}

func (s *cardlessClaimStore) PutSetting(ctx context.Context, key string, value any) error {
	cardless, err := s.checkOutboxWrite(key, value)
	if err != nil {
		return err
	}
	if err := s.DB.PutSetting(ctx, key, value); err != nil {
		return err
	}
	s.fireAfterOutbox(cardless)
	return nil
}

func (s *cardlessClaimStore) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	cardless, err := s.checkOutboxWrite(key, value)
	if err != nil {
		return 0, false, err
	}
	rev, saved, err := s.DB.CompareSettingRevision(ctx, key, expectedRev, value)
	if err != nil {
		return rev, saved, err
	}
	if saved {
		s.fireAfterOutbox(cardless)
	}
	return rev, saved, nil
}

func restartCardlessClaim(t *testing.T, store Store) (*Service, *fakeHub) {
	t.Helper()
	s, f := restartedOn(t, store)
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle, State: "idle"})
	requireSupervisionOK(t, s.ensureTodosLoaded(context.Background()))
	s.restoreSupervisePending(context.Background())
	return s, f
}

// restartCardlessClaimWithManualDigest stops timer scheduling before the
// initial settings publish loads the to-dos and restores the durable outbox.
func restartCardlessClaimWithManualDigest(t *testing.T, store *cardlessClaimStore) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{Main: "conv1", Timezone: "Asia/Shanghai"}
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle, State: "idle"})
	s := New(Options{Hub: f, Store: func() Store { return overrideDB(store.DB, store) }, Logf: testLogf(t)})
	stopSupervisionTimers(s)
	withSettings(t, f, s)
	requireSupervisionOK(t, s.ensureTodosLoaded(t.Context()))
	s.restoreSupervisePending(t.Context())
	return s, f
}

// drainMainRelays gives s the idle main conversation as the hub's next session list does (SessionsChanged drains the
// relay queues of idle conversations, drainRelays) and waits until that queue has gone out. A manager stopped during a
// direct send keeps the digest in the main conversation's durable relay queue (queueDigest); after a restart the
// restored claim waits there too, and production sends it with the first session list or when the conversation goes
// idle. An in-process restart gets no such list, so the test hands it one (#19331).
func drainMainRelays(t *testing.T, s *Service) {
	t.Helper()
	c, ok := s.session(context.Background(), "server", "conv1")
	failSupervisionIf(t, !ok, "the main conversation is not listed")
	s.drainRelays("server", []proto.Session{c})
	waitFor(t, "the main conversation's relay queue to go out", func() bool {
		b := &s.relays
		b.mu.Lock()
		queued := len(b.st.Queue["conv1"])
		draining := b.draining["conv1"]
		b.mu.Unlock()
		if queued == 0 && !draining {
			return true
		}
		if queued > 0 && !draining {
			s.drainRelays("server", []proto.Session{c})
		}
		return false
	})
}

func flushCardlessClaim(s *Service) {
	s.supervise.mu.Lock()
	s.supervise.last = time.Time{}
	s.supervise.mu.Unlock()
	s.sendDigest(context.Background())
	holdDigest(s)
}

// deliverCardlessDigest supplies the caller locks that sendDigest holds around deliverDigest. Keep the real
// timer enabled in the acknowledgment tests: it must serialize with this explicit delivery through the same locks.
func deliverCardlessDigest(s *Service, list []superviseSignal) bool {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.routingMu.RLock()
	defer b.routingMu.RUnlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	ctx := context.Background()
	return s.deliverDigest(ctx, s.settings(ctx), "conv1", list, "", time.Now(), time.Time{})
}

// queueAndDeliverCardlessDigest queues g and delivers it at once, both under digestMu. The real timer still runs.
// It cannot see g before this delivery: g's queueing arms the timer, and an immediate claim pending beside it fires the
// timer within the short gather (#13631). A signal with g's fingerprint that a digest delivered earlier still
// deduplicates g here, so a caller that needs g's first delivery keeps the digest quiet until then (#13877).
func queueAndDeliverCardlessDigest(s *Service, g superviseSignal) bool {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	s.queueSignal(g)
	b.routingMu.RLock()
	defer b.routingMu.RUnlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	ctx := context.Background()
	return s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{})
}

// legacyLedgerRow is v's row with its UpdatedAt put back to stamp, as a manager from before PendingSince left it.
// The write is guarded by the ledger's stored time (#18538), so the row names the time it replaces, not the
// back-dated one.
func legacyLedgerRow(v *Supervision, todoID string, stamp time.Time) db.TodoSupervisionRow {
	stored := v.UpdatedAt
	v.UpdatedAt = stamp
	row := v.row(todoID)
	row.StateGuard.PriorAt = &stored
	return row
}

func cardlessNotices(f *fakeHub) int {
	count := 0
	for _, text := range f.notices() {
		if strings.Contains(text, "signal=cardless_wait") {
			count++
		}
	}
	return count
}

// Exercise the real watch, durable admission, restart and sender. The fake only cancels or fails a targeted write;
// it never fabricates a pending signal. A legacy missing PendingSince must retain its existing UI meaning.
func TestCardlessClaimRecoveredPendingDeliversOnce(t *testing.T) {
	for _, mode := range []string{"marker_failure", "cancelled_after_outbox", "legacy_marker_failure", "legacy_claim", "legacy_ambiguous_marker_write"} {
		t.Run(mode, func(t *testing.T) {
			store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
			s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
			t.Cleanup(func() { stopCardlessManager(s) })
			holdDigest(s)
			waitsForReview(t, s, f, todo.ID, "Ready for review.")
			legacy := strings.HasPrefix(mode, "legacy_")
			if legacy {
				s.todos.mu.Lock()
				v := s.todos.todos[todo.ID].Supervision
				v.PendingSince = nil
				row := legacyLedgerRow(v, todo.ID, time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond))
				s.todos.mu.Unlock()
				requireSupervisionOK(t, store.DB.PutTodoSupervision(context.Background(), row))
			}
			runCardlessManager(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store.mu.Lock()
			// The ambiguous mode's first marker write commits and loses its reply; every later one fails. Both are armed
			// before the watch: its claim is immediate, so the live digest timer can retry the marker as soon as the
			// watch releases writeMu, before a failure armed after the watch would apply (#16013).
			store.failMarker = strings.Contains(mode, "marker_failure") || mode == "legacy_ambiguous_marker_write"
			store.commitMarkerError = mode == "legacy_ambiguous_marker_write"
			if mode == "cancelled_after_outbox" {
				store.afterOutbox = cancel
			}
			store.mu.Unlock()
			s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))
			if mode == "legacy_ambiguous_marker_write" {
				s.superviseWatch(ctx, time.Now().Add(cardlessSettle+2*time.Minute))
			}
			failSupervisionIf(t, mode != "legacy_claim" && todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "the injected failure still acknowledged the marker")
			if _, ok := storedSupervisePending(t, s)[todo.ID+"|"+sigCardlessWait]; !ok {
				t.Fatal("the actual watch left no durable pending claim")
			}
			stopCardlessManager(s)
			store.mu.Lock()
			store.failMarker = false
			store.mu.Unlock()
			again, nextHub := restartCardlessClaim(t, overrideDB(store.DB, store))
			flushCardlessClaim(again)
			drainMainRelays(t, again)
			// The in-process restart has two timings, each one message in all (#19331). A stop that cancels the stopped
			// manager's direct send leaves the digest in the main conversation's relay queue; drainMainRelays sends it, as
			// production's first session list after the restart does. A stop right after the live digest timer sent the
			// claim (after the check above) leaves the message with the stopped manager's hub, and the restarted manager,
			// knowing it went, sends nothing. So once is counted over both managers.
			if got := cardlessNotices(f) + cardlessNotices(nextHub); got != 1 {
				t.Fatalf("restored claim sent %d cardless messages over both managers, want 1; ledger=%+v, pending=%+v", got, todoNow(again, todo.ID).Supervision, storedSupervisePending(t, again))
			}
			if _, ok := storedSupervisePending(t, again)[todo.ID+"|"+sigCardlessWait]; ok {
				t.Fatal("delivered claim stayed in the durable outbox")
			}
			failSupervisionIf(t, legacy && todoNow(again, todo.ID).Supervision.PendingSince != nil, "claim recovery changed the legacy review's UI timestamp")
			again.superviseWatch(context.Background(), time.Now().Add(48*time.Hour))
			flushCardlessClaim(again)
			drainMainRelays(t, again)
			if got := cardlessNotices(f) + cardlessNotices(nextHub); got != 1 {
				t.Fatalf("a delivered round was repeated beyond the dedup window: %d", got)
			}
			stopCardlessManager(again)
			// Fingerprint expiry cannot make a completed round eligible again; the marker is the durable receipt.
			requireSupervisionOK(t, store.DB.PutSetting(context.Background(), superviseDedupKey, map[string]superviseFingerprint{}))
			third, thirdHub := restartCardlessClaim(t, overrideDB(store.DB, store))
			third.superviseWatch(context.Background(), time.Now().Add(48*time.Hour))
			flushCardlessClaim(third)
			drainMainRelays(t, third)
			if got := cardlessNotices(thirdHub); got != 0 {
				t.Fatalf("a delivered round was repeated after another restart: %d", got)
			}
			if mode == "marker_failure" {
				if _, err := reviewErr(third, todo.ID, map[string]any{"verdict": reviewRework, "note": "Add the missing regression."}); err != nil {
					t.Fatal(err)
				}
				waitsForReview(t, third, thirdHub, todo.ID, "The regression is ready.")
				third.superviseWatch(context.Background(), time.Now().Add(cardlessSettle+time.Minute))
				flushCardlessClaim(third)
				if got := cardlessNotices(thirdHub); got != 1 {
					t.Fatalf("the new review round was not handed back once: %d", got)
				}
			}
		})
	}
}

func TestCardlessClaimRecoveryRechecksRoundUnderWriteLock(t *testing.T) {
	store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	waitsForReview(t, s, f, todo.ID, "Ready for review.")
	runCardlessManager(t, s)
	store.mu.Lock()
	store.failMarker = true
	store.mu.Unlock()
	s.superviseWatch(context.Background(), time.Now().Add(cardlessSettle+time.Minute))
	g := pendingCardlessSignal(t, s, todo.ID)
	stopCardlessManager(s)
	store.mu.Lock()
	store.failMarker = false
	store.mu.Unlock()
	// Start the recovery attempt below after this test holds the write lock.
	again, _ := restartCardlessClaimWithManualDigest(t, store)
	again.supervise.writeMu.Lock()
	done := make(chan [2]bool, 1)
	go func() {
		valid, retry := again.completeCardlessClaim(context.Background(), g)
		done <- [2]bool{valid, retry}
	}()
	waitForSuperviseMutex(t, "completeCardlessClaim", &again.supervise.writeMu)
	for _, state := range []string{reviewRework, reviewPending} {
		if _, _, err := again.updateSupervisionLockedAt(context.Background(), todo.ID, time.Now().Add(time.Minute), func(v *Supervision) bool {
			v.State = state
			return true
		}); err != nil {
			again.supervise.writeMu.Unlock()
			t.Fatal(err)
		}
	}
	again.supervise.writeMu.Unlock()
	if got := <-done; got != [2]bool{false, false} {
		t.Fatalf("stale claim after a new review round: valid/retry = %v", got)
	}
	failSupervisionIf(t, todoNow(again, todo.ID).Supervision.CardlessToldAt != nil, "the old pending claim stamped the new review round")
}

func TestCardlessClaimLegacyCompletedMarker(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "marker_only"
		if pending {
			name = "old_queued_signal"
		}
		t.Run(name, func(t *testing.T) {
			store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
			s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
			runCardlessManager(t, s)
			t.Cleanup(func() { stopCardlessManager(s) })
			holdDigest(s)
			waitsForReview(t, s, f, todo.ID, "Ready for review.")
			// Finish the review's writes before installing the legacy row
			// and handing the outbox to the restarted manager.
			turnsQuiet(t, s, todo.ID)
			stopCardlessManager(s)
			stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
			v := todoNow(s, todo.ID).Supervision.clone()
			v.PendingSince, v.CardlessToldAt = nil, &stamp
			requireSupervisionOK(t, store.DB.PutTodoSupervision(context.Background(), legacyLedgerRow(v, todo.ID, stamp)))
			again, nextHub := restartCardlessClaimWithManualDigest(t, store)
			if pending {
				g := superviseSignal{Todo: todo.ID, Kind: sigCardlessWait, Key: "cardless@" + stamp.Add(-time.Hour).Format(time.RFC3339Nano), At: stamp}
				again.signal(g)
				if got := storedSupervisePending(t, again)[g.id()]; got.Key != g.Key {
					t.Fatalf("legacy claim did not reach the outbox: %+v", got)
				}
			}
			again.superviseWatch(context.Background(), time.Now().Add(48*time.Hour))
			flushCardlessClaim(again)
			if pending {
				waitFor(t, "the legacy claim delivery", func() bool { return cardlessNotices(nextHub) > 0 })
			}
			want := 0
			if pending {
				want = 1
			}
			if got := cardlessNotices(nextHub); got != want {
				t.Fatalf("legacy claim delivered %d times, want %d", got, want)
			}
		})
	}
}

// A digest can read the first pending claim before a later watch retries its failed marker. Keep that claim's
// identity stable, and recheck the exact outbox member after the worker read, before acknowledging it.
func TestCardlessClaimLegacyRetryDuringRecovery(t *testing.T) {
	store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	waitsForReview(t, s, f, todo.ID, "Ready for review.")
	stopCardlessManager(s) // this test drives watch and digest explicitly, with no timer racing the RPC gate
	s.todos.mu.Lock()
	v := s.todos.todos[todo.ID].Supervision
	v.PendingSince = nil
	row := legacyLedgerRow(v, todo.ID, time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond))
	s.todos.mu.Unlock()
	requireSupervisionOK(t, store.DB.PutTodoSupervision(context.Background(), row))
	store.mu.Lock()
	store.failMarker = true
	store.mu.Unlock()
	now := time.Now()
	s.superviseWatch(context.Background(), now)
	g := pendingCardlessSignal(t, s, todo.ID)
	watchEntered, watchResume := make(chan struct{}), make(chan struct{})
	digestEntered, digestResume := make(chan struct{}), make(chan struct{})
	var watchOnce, digestOnce sync.Once
	releaseWatch := func() { watchOnce.Do(func() { close(watchResume) }) }
	releaseDigest := func() { digestOnce.Do(func() { close(digestResume) }) }
	defer releaseWatch()
	defer releaseDigest()
	reads := 0 // accessed only with the fake hub's mutex, as nodeAnswer requires
	f.answerNode(DeviceSessionsList, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "box" {
			reads++
			var entered, resume chan struct{}
			switch reads {
			case 1:
				entered, resume = watchEntered, watchResume
			case 2:
				entered, resume = digestEntered, digestResume
			}
			if entered != nil {
				f.mu.Unlock()
				close(entered)
				<-resume
				f.mu.Lock()
			}
		}
		return map[string]any{"sessions": f.sessions[machine]}, nil
	})
	// Let the second watch pass pruneAllStoppedDedup before the old digest acquires dedupMu. Their worker reads
	// then overlap without bypassing either production caller's locks or changing the pending-review fixture.
	watchDone := make(chan struct{})
	go func() {
		s.superviseWatch(context.Background(), now.Add(time.Minute))
		close(watchDone)
	}()
	select {
	case <-watchEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the second watch never reached its worker read")
	}
	done := make(chan bool, 1)
	go func() {
		done <- deliverCardlessDigest(s, []superviseSignal{g})
	}()
	select {
	case <-digestEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old digest never reached its worker read")
	}
	releaseWatch()
	select {
	case <-watchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the second watch did not finish after its worker read resumed")
	}
	store.mu.Lock()
	store.failMarker = false
	store.mu.Unlock()
	releaseDigest()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the old digest did not finish after the worker read resumed")
	}
	flushCardlessClaim(s)
	if got := cardlessNotices(f); got != 1 {
		t.Fatalf("a watch retry racing recovery delivered %d hand-backs, want 1; ledger=%+v pending=%+v", got, todoNow(s, todo.ID).Supervision, storedSupervisePending(t, s))
	}
}

// Each delivery exit must leave the failed marker's pending record intact: all-retry, a sibling that sends, and a
// sibling whose already-delivered fingerprint suppresses it. The next manager must recover and really send the claim.
func TestCardlessClaimRetrySurvivesDigestAcknowledgment(t *testing.T) {
	for _, mode := range []string{"all_retry", "delivered_sibling", "deduplicated_sibling"} {
		t.Run(mode, func(t *testing.T) {
			store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
			s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
			t.Cleanup(func() { stopCardlessManager(s) })
			if mode == "deduplicated_sibling" {
				// The sibling's first delivery below must be the first of its fingerprint, which the review that
				// waitsForReview leaves pending shares (a review's key is not part of it). The claim is immediate, so
				// the timer could deliver that review first; no digest runs until the sibling went (#13877).
				quietDigest(s)
			}
			holdDigest(s)
			waitsForReview(t, s, f, todo.ID, "Ready for review.")
			runCardlessManager(t, s)
			store.mu.Lock()
			store.failMarker = true
			store.mu.Unlock()
			s.superviseWatch(context.Background(), time.Now().Add(cardlessSettle+time.Minute))
			g := pendingCardlessSignal(t, s, todo.ID)
			list := []superviseSignal{g}
			if mode != "all_retry" {
				sibling := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "review-sibling", At: time.Now()}
				if mode == "deduplicated_sibling" {
					failSupervisionIf(t, !queueAndDeliverCardlessDigest(s, sibling), "the sibling's first real delivery failed")
					rearmDigest(s) // the real timer races the delivery under test, as in the other modes
				}
				s.queueSignal(sibling)
				list = append(list, sibling)
			}
			deliverCardlessDigest(s, list)
			if _, ok := storedSupervisePending(t, s)[g.id()]; !ok {
				t.Fatal("digest acknowledged a marker failure that it should retry")
			}
			failSupervisionIf(t, cardlessNotices(f) != 0 || todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "a failed marker was treated as a delivered claim")
			stopCardlessManager(s)
			store.mu.Lock()
			store.failMarker = false
			store.mu.Unlock()
			again, nextHub := restartCardlessClaim(t, overrideDB(store.DB, store))
			flushCardlessClaim(again)
			if got := cardlessNotices(nextHub); got != 1 {
				t.Fatalf("retry survived but did not deliver after restart: %d", got)
			}
		})
	}
}

func (s *cardlessClaimStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	fail := s.failMarker
	ambiguous := s.commitMarkerError && row.CardlessToldAt != nil
	if ambiguous {
		s.commitMarkerError = false
	}
	s.mu.Unlock()
	if ambiguous { // the one lost reply comes before a standing failMarker
		if err := s.DB.PutTodoSupervision(ctx, row); err != nil {
			return err
		}
		return errors.New("injected lost reply after marker commit")
	}
	told := row.CardlessToldAt != nil
	if !told && len(row.Waits) > 0 {
		var wait OwnerWait
		told = json.Unmarshal(row.Waits, &wait) == nil && wait.CardlessToldAt != nil
	}
	if fail && told {
		return errors.New("injected cardless marker failure")
	}
	return s.DB.PutTodoSupervision(ctx, row)
}

func TestCardlessClaimOutboxFailureRetriesAfterRestart(t *testing.T) {
	store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
	runCardlessManager(t, s)
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	waitsForReview(t, s, f, todo.ID, "Ready for review.")
	// Drive admission and recovery explicitly. An immediate cardless signal
	// can otherwise be taken from pending before either assertion.
	turnsQuiet(t, s, todo.ID)
	stopCardlessManager(s)
	store.mu.Lock()
	store.failOutbox = true
	store.mu.Unlock()
	now := time.Now().Add(cardlessSettle + time.Minute)
	s.superviseWatch(context.Background(), now)
	failSupervisionIf(t, !slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait), "the watch did not attempt to queue the cardless claim")
	if _, ok := storedSupervisePending(t, s)[todo.ID+"|"+sigCardlessWait]; ok || todoNow(s, todo.ID).Supervision.CardlessToldAt != nil {
		t.Fatal("the failed write left a durable claim or acknowledged the review round")
	}
	store.mu.Lock()
	store.failOutbox = false
	store.mu.Unlock()
	again, _ := restartCardlessClaimWithManualDigest(t, store)
	again.superviseWatch(context.Background(), now.Add(time.Minute))
	if !slices.Contains(pendingKinds(again, todo.ID), sigCardlessWait) {
		t.Fatalf("the failed outbox write permanently spent the review round across restart: ledger=%+v pending=%+v", todoNow(again, todo.ID).Supervision, storedSupervisePending(t, again))
	}
}

func TestCardlessClaimMarkerFailureKeepsRecoveryRecord(t *testing.T) {
	store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
	runCardlessManager(t, s)
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	waitsForReview(t, s, f, todo.ID, "Ready for review.")
	turnsQuiet(t, s, todo.ID)
	stopCardlessManager(s)
	store.mu.Lock()
	store.failMarker = true
	store.mu.Unlock()
	s.superviseWatch(context.Background(), time.Now().Add(cardlessSettle+time.Minute))
	failSupervisionIf(t, todoNow(s, todo.ID).Supervision.CardlessToldAt != nil, "the failed marker write acknowledged the review round")
	store.mu.Lock()
	store.failMarker = false
	store.mu.Unlock()
	again, _ := restartCardlessClaimWithManualDigest(t, store)
	failSupervisionIf(t, !slices.Contains(pendingKinds(again, todo.ID), sigCardlessWait), "the failed marker write left no durable claim for restart to recover")
	if _, ok := storedSupervisePending(t, again)[todo.ID+"|"+sigCardlessWait]; !ok || cardlessNotices(f) != 0 {
		t.Fatal("recovery requires a durable claim with no earlier hand-back")
	}
	// This fresh claim is still inside the production gather window. Let the manual digest deliver it now.
	setSuperviseTimings(again, shortSuperviseTimings)
	flushCardlessClaim(again)
	if got := cardlessNotices(again.hub.(*fakeHub)); got != 1 || todoNow(again, todo.ID).Supervision.CardlessToldAt == nil {
		t.Fatalf("restored claim produced %d notices, want one notice with a persisted marker", got)
	}
	if _, ok := storedSupervisePending(t, again)[todo.ID+"|"+sigCardlessWait]; ok {
		t.Fatal("the delivered claim remained in the durable outbox")
	}
}

func TestOwnerWaitCardlessClaimRecoversAfterMarkerFailure(t *testing.T) {
	store := &cardlessClaimStore{DB: taskRecoveryDatabase(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(store.DB, store))
	t.Cleanup(func() { stopCardlessManager(s) })
	holdDigest(s)
	ctx := context.Background()
	stopOnOwner(t, s, f, todo.ID)
	runCardlessManager(t, s)
	store.mu.Lock()
	store.failMarker = true
	store.mu.Unlock()
	wait := todoNow(s, todo.ID).Supervision.Waits
	s.superviseWatch(ctx, wait.At.Add(cardlessSettle+time.Minute))
	g := pendingCardlessSignal(t, s, todo.ID)
	if w := todoNow(s, todo.ID).Supervision.Waits; w == nil || w.CardlessToldAt != nil {
		t.Fatalf("the failed marker write still acknowledged the owner wait: %+v", w)
	}
	if _, ok := storedSupervisePending(t, s)[g.id()]; !ok {
		t.Fatal("the failed marker write left no durable owner-wait claim")
	}
	stopCardlessManager(s)
	store.mu.Lock()
	store.failMarker = false
	store.mu.Unlock()
	again, nextHub := restartCardlessClaimWithManualDigest(t, store)
	if valid, retry := again.completeCardlessClaim(ctx, g); !valid || retry {
		t.Fatalf("owner-wait claim completion = valid %v retry %v", valid, retry)
	}
	if w := todoNow(again, todo.ID).Supervision.Waits; w == nil || w.CardlessToldAt == nil {
		t.Fatalf("the recovered owner wait was not stamped: %+v", w)
	}
	setSuperviseTimings(again, shortSuperviseTimings)
	flushCardlessClaim(again)
	drainMainRelays(t, again)
	if got := cardlessNotices(f) + cardlessNotices(nextHub); got != 1 { // once over both managers (#19331)
		t.Fatalf("the recovered owner-wait claim delivered %d messages over both managers, want 1", got)
	}
}
