package meetingroom

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func newJustMeService(t *testing.T, sessions *fakeSessions, agents *fakeAgents, settings *fakeSettings) *Service {
	t.Helper()
	opts := []Option{WithSessions(sessions), WithAgents(agents)}
	if settings != nil {
		opts = append(opts, WithSettings(settings))
	}
	return New(opts...)
}

func validJustMeInput() justMeInput {
	return justMeInput{
		MeetingID: "11111111-1111-4111-8111-111111111111",
		Title:     "Design review",
		Calendar:  "Weekly sync",
		At:        "12:34",
		Text:      "What did we decide?",
		ClientID:  "msg-1",
	}
}

// TestJustMeExistingSuccessReleasesLease proves the PR #37338 contract: after
// N successful sends every lease handle is settled (released, never rolled
// back) and no active handle remains.
func TestJustMeExistingSuccessReleasesLease(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{}
	settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main-session"}}
	s := newJustMeService(t, sessions, agents, settings)
	ctx := context.Background()

	const n = 20
	for i := 0; i < n; i++ {
		in := validJustMeInput()
		in.ClientID = "msg-" + itoa(i)
		res, err := s.JustMeSend(ctx, in)
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		if res.Machine != "m1" || res.Session != "main-session" {
			t.Fatalf("result = %+v", res)
		}
	}

	marks, rollbacks, releases := sessions.snapshot()
	if len(marks) != n {
		t.Fatalf("marks = %d, want %d", len(marks), n)
	}
	if rollbacks != 0 {
		t.Fatalf("rollbacks = %d, want 0 on success", rollbacks)
	}
	if releases != n {
		t.Fatalf("releases = %d, want %d", releases, n)
	}
	for i, m := range marks {
		if !m.Released || m.Rolled {
			t.Fatalf("mark %d not released cleanly: %+v", i, m)
		}
	}
	_, _, spoke, _ := agents.calls()
	if len(spoke) != n || spoke[0] != "m1/main-session" {
		t.Fatalf("UserSpoke calls = %v", spoke)
	}
}

// TestJustMeExistingUndeliveredRollsBackOnce proves an undelivered error
// triggers exactly one rollback and no release.
func TestJustMeExistingUndeliveredRollsBackOnce(t *testing.T) {
	for _, err := range []error{ErrNoDevice, ErrClosed, &fakeRPCError{code: codeBadRequest}, NewDeliveryError(codeMachineOffline, true, nil)} {
		t.Run(err.Error(), func(t *testing.T) {
			sessions := newFakeSessions()
			agents := &fakeAgents{sendErr: err}
			settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main"}}
			s := newJustMeService(t, sessions, agents, settings)

			_, sendErr := s.JustMeSend(context.Background(), validJustMeInput())
			if sendErr == nil {
				t.Fatal("want send error")
			}
			_, rollbacks, releases := sessions.snapshot()
			if rollbacks != 1 {
				t.Fatalf("rollbacks = %d, want exactly 1", rollbacks)
			}
			if releases != 0 {
				t.Fatalf("releases = %d, want 0 on rollback path", releases)
			}
		})
	}
}

// TestJustMeExistingTimeoutReleasesNotRollsBack proves unknown/timeout results
// release the bridge handle without rolling the Core mark back.
func TestJustMeExistingTimeoutReleasesNotRollsBack(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{sendErr: errors.New("context deadline exceeded")}
	settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main"}}
	s := newJustMeService(t, sessions, agents, settings)

	_, err := s.JustMeSend(context.Background(), validJustMeInput())
	if err == nil {
		t.Fatal("want error")
	}
	_, rollbacks, releases := sessions.snapshot()
	if rollbacks != 0 {
		t.Fatalf("rollbacks = %d, timeout must not roll back", rollbacks)
	}
	if releases != 1 {
		t.Fatalf("releases = %d, want 1", releases)
	}
}

// TestJustMeStartNewSessionSuccessReleases proves the no-main-chat path marks
// the derived session, starts it, and releases the provisional lease.
func TestJustMeStartNewSessionSuccessReleases(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{startRes: startResult{Machine: "m1", Session: ""}}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}} // machine but no session
	s := newJustMeService(t, sessions, agents, settings)

	res, err := s.JustMeSend(context.Background(), validJustMeInput())
	if err != nil {
		t.Fatal(err)
	}
	if res.Machine != "m1" {
		t.Fatalf("machine = %q", res.Machine)
	}
	starts, _, _, _ := agents.calls()
	if len(starts) != 1 || !starts[0].req.Main || starts[0].req.NewSessionID == "" {
		t.Fatalf("start calls = %+v", starts)
	}
	wantSession := starts[0].req.NewSessionID
	if res.Session != wantSession {
		t.Fatalf("session = %q want %q", res.Session, wantSession)
	}
	marks, rollbacks, releases := sessions.snapshot()
	if len(marks) != 1 || marks[0].Session != wantSession {
		t.Fatalf("marks = %+v", marks)
	}
	if rollbacks != 0 || releases != 1 {
		t.Fatalf("rollbacks=%d releases=%d", rollbacks, releases)
	}
}

// TestJustMeStartNodeRewritesSession proves the provisional mark is rolled
// back and a mark on the actual session is taken and released.
func TestJustMeStartNodeRewritesSession(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{startRes: startResult{Machine: "m2", Session: "node-picked-id"}}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	s := newJustMeService(t, sessions, agents, settings)

	res, err := s.JustMeSend(context.Background(), validJustMeInput())
	if err != nil {
		t.Fatal(err)
	}
	if res.Session != "node-picked-id" || res.Machine != "m2" {
		t.Fatalf("result = %+v", res)
	}
	marks, rollbacks, releases := sessions.snapshot()
	if len(marks) != 2 {
		t.Fatalf("marks = %+v, want provisional + actual", marks)
	}
	wantSession := ""
	starts, _, _, _ := agents.calls()
	if len(starts) == 1 {
		wantSession = starts[0].req.NewSessionID
	}
	if marks[0].Session != wantSession || !marks[0].Rolled {
		t.Fatalf("provisional mark = %+v, want rolled %q", marks[0], wantSession)
	}
	if !marks[1].Released || marks[1].Session != "node-picked-id" || marks[1].Machine != "m2" {
		t.Fatalf("actual mark = %+v", marks[1])
	}
	if rollbacks != 1 || releases != 1 {
		t.Fatalf("rollbacks=%d releases=%d", rollbacks, releases)
	}
}

// TestJustMeStartUndeliveredRollsBack proves a failed start that did not
// deliver rolls the provisional mark back once.
func TestJustMeStartUndeliveredRollsBack(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{startErr: ErrNoDevice}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	s := newJustMeService(t, sessions, agents, settings)

	if _, err := s.JustMeSend(context.Background(), validJustMeInput()); err == nil {
		t.Fatal("want error")
	}
	_, rollbacks, releases := sessions.snapshot()
	if rollbacks != 1 || releases != 0 {
		t.Fatalf("rollbacks=%d releases=%d", rollbacks, releases)
	}
}

// TestJustMeConcurrentSuccessZeroHandles races N sends and asserts the total
// settled handles with no leaked active mark.
func TestJustMeConcurrentSuccessZeroHandles(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{}
	settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main"}}
	s := newJustMeService(t, sessions, agents, settings)

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := validJustMeInput()
			in.ClientID = "c" + itoa(i)
			if _, err := s.JustMeSend(context.Background(), in); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	marks, rollbacks, releases := sessions.snapshot()
	if len(marks) != 32 || releases != 32 || rollbacks != 0 {
		t.Fatalf("marks=%d releases=%d rollbacks=%d", len(marks), releases, rollbacks)
	}
}

// TestLeaseHandleSettlesOnce proves Rollback/Release share one gate.
func TestLeaseHandleSettlesOnce(t *testing.T) {
	rb, rel := 0, 0
	h := newLeaseHandle(func() { rb++ }, func() { rel++ })
	h.Rollback()
	h.Release()
	h.Rollback()
	h.Release()
	if rb != 1 || rel != 0 {
		t.Fatalf("rb=%d rel=%d, want rollback wins once", rb, rel)
	}
	if !h.Settled() {
		t.Fatal("handle should be settled")
	}
}

type failingCheckedMarkSessions struct {
	*fakeSessions
	err error
}

func (s *failingCheckedMarkSessions) SessionJustMeMarkChecked(context.Context, string, string) (string, error) {
	return "", s.err
}

func (s *failingCheckedMarkSessions) SessionJustMeRollbackChecked(context.Context, string) error {
	return nil
}

func (s *failingCheckedMarkSessions) SessionJustMeReleaseChecked(context.Context, string) error {
	return nil
}

func TestJustMeFailedCheckedMarkPreventsSend(t *testing.T) {
	markErr := errors.New("mark rejected")
	sessions := &failingCheckedMarkSessions{fakeSessions: newFakeSessions(), err: markErr}
	agents := &fakeAgents{}
	settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main-session"}}
	s := New(WithSessions(sessions), WithAgents(agents), WithSettings(settings))

	_, err := s.JustMeSend(context.Background(), validJustMeInput())
	if !errors.Is(err, markErr) {
		t.Fatalf("JustMeSend error = %v, want mark error", err)
	}
	starts, sends, spoke, stops := agents.calls()
	if len(starts) != 0 || len(sends) != 0 || len(spoke) != 0 || len(stops) != 0 {
		t.Fatalf("agent was called after mark failure: starts=%d sends=%d spoke=%v stops=%v",
			len(starts), len(sends), spoke, stops)
	}
}
