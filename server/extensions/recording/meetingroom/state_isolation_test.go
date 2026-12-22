package meetingroom

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// durableTestDocs is an in-memory meeting-state store for restart/race tests.
type durableTestDocs struct {
	mu        sync.Mutex
	terminal  bool
	stopCalls int
	stopErr   error
	writeErr  error
	followups map[string]*docwriter.MeetingFollowup
}

func newDurableTestDocs() *durableTestDocs {
	return &durableTestDocs{followups: map[string]*docwriter.MeetingFollowup{}}
}

func (d *durableTestDocs) Stop(_ context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopCalls++
	if d.stopErr != nil {
		return nil, d.stopErr
	}
	return &docwriter.WriteOutcome{Changed: !d.terminal, Complete: true, Stopped: true}, nil
}

func (d *durableTestDocs) Speakers(context.Context, docwriter.SpeakersRequest) (*docwriter.SpeakersOutcome, error) {
	return &docwriter.SpeakersOutcome{Changed: true}, nil
}

func (d *durableTestDocs) RecordingTerminal(context.Context, string) (*docwriter.TerminalState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := &docwriter.TerminalState{Complete: d.terminal, Stopped: d.terminal}
	if d.terminal {
		st.EndedAt = time.Unix(100, 0).UTC()
	}
	return st, nil
}

func (d *durableTestDocs) ReadMeetingFollowup(_ context.Context, id string) (*docwriter.MeetingFollowup, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f := d.followups[id]
	if f == nil {
		return nil, nil
	}
	cp := *f
	return &cp, nil
}

func (d *durableTestDocs) WriteMeetingFollowup(_ context.Context, id string, f *docwriter.MeetingFollowup) (*docwriter.WriteOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writeErr != nil {
		return nil, d.writeErr
	}
	if f == nil {
		delete(d.followups, id)
	} else {
		cp := *f
		d.followups[id] = &cp
	}
	return &docwriter.WriteOutcome{Changed: true}, nil
}

func (d *durableTestDocs) setTerminal(v bool) {
	d.mu.Lock()
	d.terminal = v
	d.mu.Unlock()
}

func (d *durableTestDocs) stopCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopCalls
}

func (d *durableTestDocs) peekFollowup(id string) *docwriter.MeetingFollowup {
	d.mu.Lock()
	defer d.mu.Unlock()
	f := d.followups[id]
	if f == nil {
		return nil
	}
	cp := *f
	return &cp
}

type orderedStartAgent struct {
	*fakeAgents
	docs       *durableTestDocs
	meetingID  string
	sawPending bool
}

func (a *orderedStartAgent) StartAgent(ctx context.Context, req startRequest) (startResult, error) {
	if f := a.docs.peekFollowup(a.meetingID); f != nil {
		a.sawPending = f.Pending && f.OpID == "msg-1" && f.SessionID == FollowupSessionID(a.meetingID)
	}
	return a.fakeAgents.StartAgent(ctx, req)
}

func TestFollowupDurablePendingBeforeStartAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	docs := newDurableTestDocs()
	agents := &orderedStartAgent{
		fakeAgents: &fakeAgents{startRes: startResult{Machine: "m1", Session: "fu-made"}},
		docs:       docs,
		meetingID:  "rec-durable",
	}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	s := New(WithDocs(docs), WithAgents(agents), WithSettings(settings))

	in := followupInput{MeetingID: "rec-durable", MessageID: "msg-1", Text: "hello"}
	if _, err := s.SendFollowup(ctx, in); err != nil {
		t.Fatal(err)
	}
	if !agents.sawPending {
		t.Fatal("StartAgent ran before the pending follow-up was persisted")
	}
	if f := docs.peekFollowup("rec-durable"); f == nil || f.Pending || f.SessionID != "fu-made" {
		t.Fatalf("settled follow-up = %+v", f)
	}

	// A new Service over the same document store must recover the settled
	// conversation without starting another session.
	agents2 := &fakeAgents{}
	s2 := New(WithDocs(docs), WithAgents(agents2), WithSettings(settings))
	if _, err := s2.SendFollowup(ctx, followupInput{MeetingID: "rec-durable", MessageID: "msg-2", Text: "again"}); err != nil {
		t.Fatal(err)
	}
	starts, sends, _, _ := agents2.calls()
	if len(starts) != 0 || len(sends) != 1 {
		t.Fatalf("after restart starts=%d sends=%d, want one send and no creation", len(starts), len(sends))
	}
}

func TestFollowupDurablePendingRecoveredAndVerified(t *testing.T) {
	ctx := context.Background()
	docs := newDurableTestDocs()
	docs.followups["rec-pending"] = &docwriter.MeetingFollowup{
		MachineID: "m1", SessionID: "fu-target", Pending: true, OpID: "msg-1",
	}
	finder := FollowupFinderFunc(func(_ context.Context, recordingID, machine, session string) (FollowupLocation, bool, error) {
		if recordingID != "rec-pending" || machine != "m1" || session != "fu-target" {
			t.Fatalf("lookup = %q %q %q", recordingID, machine, session)
		}
		return FollowupLocation{Machine: "m1", Session: "fu-real"}, true, nil
	})
	agents := &fakeAgents{}
	s := New(WithDocs(docs), WithAgents(agents), WithSettings(&fakeSettings{mc: mainChat{Machine: "m1"}}), WithFollowupFinder(finder))

	got, err := s.SendFollowup(ctx, followupInput{MeetingID: "rec-pending", MessageID: "msg-1", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || got.Session != "fu-real" {
		t.Fatalf("result = %+v", got)
	}
	starts, _, _, _ := agents.calls()
	if len(starts) != 0 {
		t.Fatalf("starts = %d, found session must not be recreated", len(starts))
	}
	f := docs.peekFollowup("rec-pending")
	if f == nil || f.Pending || f.SessionID != "fu-real" {
		t.Fatalf("persisted follow-up = %+v", f)
	}
}

func TestFollowupDurableWriteFailurePreventsStart(t *testing.T) {
	docs := newDurableTestDocs()
	boom := errors.New("meeting write unavailable")
	docs.writeErr = boom
	agents := &fakeAgents{}
	s := New(WithDocs(docs), WithAgents(agents), WithSettings(&fakeSettings{mc: mainChat{Machine: "m1"}}))

	if _, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-write-fail", MessageID: "msg-1"}); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want write failure", err)
	}
	starts, _, _, _ := agents.calls()
	if len(starts) != 0 {
		t.Fatalf("StartAgent called without a durable pending record: %d", len(starts))
	}
}

type blockingGuestSessions struct {
	*fakeSessions
	entered chan struct{}
	release chan struct{}
	drops   atomic.Int32
	once    sync.Once
}

func (s *blockingGuestSessions) GuestDrop(ctx context.Context, session string) error {
	s.drops.Add(1)
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type countingSummaries struct{ calls atomic.Int32 }

func (s *countingSummaries) AskMinutesSilent(context.Context, string, bool) (*summarywriter.MinutesResult, error) {
	s.calls.Add(1)
	return &summarywriter.MinutesResult{}, nil
}

func TestStopGracePersistedCompletionReturnsEnded(t *testing.T) {
	ctx := context.Background()
	docs := newDurableTestDocs()
	agents := &fakeAgents{stopAnswer: true}
	sessions := newFakeSessions()
	summaries := &countingSummaries{}
	s := New(WithDocs(docs), WithAgents(agents), WithSessions(sessions), WithSummaries(summaries))

	first, err := s.StopMeeting(ctx, "rec-terminal", StopOptions{Machine: "m1", Session: "room-s"})
	if err != nil || first.State != StopStopping {
		t.Fatalf("first stop = %+v err=%v", first, err)
	}
	docs.setTerminal(true)

	out, err := s.StopMeeting(ctx, "rec-terminal", StopOptions{TriggerMinutes: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StopEnded {
		t.Fatalf("persisted completion answer = %q, want ended", out.State)
	}
	if docs.stopCount() != 1 {
		t.Fatalf("hub-end Stop calls = %d, want 1", docs.stopCount())
	}
	if got := summaries.calls.Load(); got != 1 {
		t.Fatalf("minutes calls = %d, want 1", got)
	}
}

func TestStopGraceCompletionRaceCleansAndTriggersOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: now}
	docs := newDurableTestDocs()
	agents := &fakeAgents{stopAnswer: true}
	sessions := &blockingGuestSessions{
		fakeSessions: newFakeSessions(),
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	summaries := &countingSummaries{}
	s := New(
		WithClock(clock),
		WithDocs(docs),
		WithAgents(agents),
		WithSessions(sessions),
		WithSummaries(summaries),
	)

	first, err := s.StopMeeting(ctx, "rec-race", StopOptions{Machine: "m1", Session: "room-s"})
	if err != nil {
		t.Fatal(err)
	}
	if first.State != StopStopping {
		t.Fatalf("first stop = %+v, want stopping", first)
	}

	// The recorder's final upload wins while the grace timer is pending.
	docs.setTerminal(true)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := s.StopMeeting(ctx, "rec-race", StopOptions{TriggerMinutes: true})
		errs <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := s.EndMeeting(ctx, "rec-race", StopOptions{TriggerMinutes: true})
		errs <- err
	}()
	close(start)
	<-sessions.entered
	close(sessions.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if got := sessions.drops.Load(); got != 1 {
		t.Fatalf("GuestDrop calls = %d, want 1", got)
	}
	if got := summaries.calls.Load(); got != 1 {
		t.Fatalf("minutes calls = %d, want 1", got)
	}

	// A later repeated stop re-reads the terminal document but must not repeat
	// room cleanup or the minutes trigger.
	out, err := s.StopMeeting(ctx, "rec-race", StopOptions{TriggerMinutes: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StopEnded {
		t.Fatalf("repeated stop = %+v, want ended", out)
	}
	if got := sessions.drops.Load(); got != 1 {
		t.Fatalf("GuestDrop after repeat = %d", got)
	}
	if got := summaries.calls.Load(); got != 1 {
		t.Fatalf("minutes after repeat = %d", got)
	}
}

func TestAskSameUUIDInTwoMeetingsIsIsolated(t *testing.T) {
	b := newAskBook()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	const id = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	newAsk := func(recordingID, question string) *liveAsk {
		a, err := ParseAsk(AskRequest{ID: id, RecordingID: recordingID, Question: question})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := newAsk("rec-a", "question a")
	cb, chA, created, err := b.start(a, now)
	if err != nil || !created || cb != a || chA == nil {
		t.Fatalf("start A = %+v %v %v", cb, created, err)
	}
	bb := newAsk("rec-b", "question b")
	cb, chB, created, err := b.start(bb, now)
	if err != nil || !created || cb != bb || chB == nil || chA == chB {
		t.Fatalf("start B = %+v %v %v", cb, created, err)
	}

	if b.getFor("rec-a", id) != a || b.getFor("rec-b", id) != bb {
		t.Fatal("scoped lookup returned the wrong ask")
	}
	if b.get(id) != nil {
		t.Fatal("ambiguous bare lookup must fail closed")
	}
	if b.answer(id, "wrong", nil, now) {
		t.Fatal("ambiguous bare answer must not settle either meeting")
	}
	if !b.answerFor("rec-a", id, "answer a", nil, now) {
		t.Fatal("answerFor A failed")
	}
	if a.State != AskAnswered || a.Answer != "answer a" {
		t.Fatalf("A = %+v", a)
	}
	if bb.State != AskPending {
		t.Fatalf("B leaked A's answer: %+v", bb)
	}
	if b.failFor("rec-a", id, "wrong meeting") {
		t.Fatal("A is already answered and must not fail")
	}
	if !b.failFor("rec-b", id, AskErrorModelTimeout) {
		t.Fatal("failFor B failed")
	}
	if bb.State != AskFailed || bb.Error != AskErrorModelTimeout {
		t.Fatalf("B = %+v", bb)
	}

	// Finishing A with B's scope must not release A or close its channel.
	b.finishFor("rec-b", id, chA)
	select {
	case <-chA:
		t.Fatal("wrong-scope finish closed A's channel")
	default:
	}
	if b.runningCount("rec-a") != 1 || b.runningCount("rec-b") != 1 {
		t.Fatalf("running A=%d B=%d", b.runningCount("rec-a"), b.runningCount("rec-b"))
	}
	b.finishFor("rec-a", id, chA)
	if b.runningCount("rec-a") != 0 || b.runningCount("rec-b") != 1 {
		t.Fatalf("after finish A: A=%d B=%d", b.runningCount("rec-a"), b.runningCount("rec-b"))
	}
	b.finishFor("rec-b", id, chB)

	// Retrying B after failure starts a fresh runner on B only; A stays answered.
	retry := newAsk("rec-b", "question b")
	got, chB2, created, err := b.start(retry, now.Add(time.Second))
	if err != nil || created || got != bb || chB2 == nil {
		t.Fatalf("retry B = %+v ch=%v created=%v err=%v", got, chB2, created, err)
	}
	if a.State != AskAnswered || bb.State != AskPending {
		t.Fatalf("after retry A=%s B=%s", a.State, bb.State)
	}
	b.finishFor("rec-b", id, chB2)
}
