package codexwake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type memoryStore struct {
	rows   map[string]State
	fences map[string]string
}

func (s *memoryStore) GetCodexWakeFence(_ context.Context, machine, session string) (string, time.Time, error) {
	return s.fences[machine+"\x00"+session], time.Time{}, nil
}

func (s *memoryStore) SetCodexWakeFence(_ context.Context, machine, session, generation string, _ time.Time) error {
	if s.fences == nil {
		s.fences = map[string]string{}
	}
	s.fences[machine+"\x00"+session] = generation
	return nil
}

func (s *memoryStore) GetCodexWakeRecovery(_ context.Context, machine, session string) (State, bool, error) {
	row, ok := s.rows[machine+"\x00"+session]
	return row, ok, nil
}

func (s *memoryStore) PutCodexWakeRecovery(_ context.Context, row State) error {
	if s.rows == nil {
		s.rows = map[string]State{}
	}
	s.rows[string(row.MachineID)+"\x00"+string(row.SessionID)] = row
	return nil
}

func (s *memoryStore) DueCodexWakeRecoveries(_ context.Context, now time.Time, _ int) ([]State, error) {
	var out []State
	for _, row := range s.rows {
		if !row.Done && row.Attempts > 0 && !row.NextAttemptAt.After(now) {
			out = append(out, row)
		}
	}
	return out, nil
}

func TestRecoverContinuesAttemptBudgetAcrossRestart(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	generation := "wake:park-1"
	ctx, cancel := context.WithCancel(ctx)
	var first Book
	calls := 0
	_, err := first.Recover(ctx, store, k, generation, time.Hour, func(context.Context, int) error {
		calls++
		cancel()
		return errors.New("dialog open")
	})
	cancel()
	if err == nil || calls != 1 {
		t.Fatalf("first process calls=%d err=%v", calls, err)
	}
	ctx = context.Background()
	row, _, _ := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
	row.NextAttemptAt = time.Now().Add(-time.Second)
	_ = store.PutCodexWakeRecovery(ctx, row)
	var restarted Book
	result, err := restarted.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		calls++
		return nil
	})
	if err != nil || calls != 2 || result.State.Attempts != 2 || !result.State.Done {
		t.Fatalf("restart result=%+v calls=%d err=%v", result, calls, err)
	}
	var third Book
	_, err = third.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		t.Fatal("successful episode ran again")
		return nil
	})
	if err != nil {
		t.Fatalf("completed success returned error: %v", err)
	}
}

// A wake that is about to be delivered reads the live goal again even after this episode's resume succeeded: the goal
// can have been paused again since (#33849). A terminal failure still answers from its record.
func TestRecoverLiveRunsAFinishedEpisodeAgain(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	calls := 0
	ok := func(context.Context, int) error { calls++; return nil }
	for i, live := range []bool{false, false, true, true} {
		result, err := new(Book).RecoverLive(ctx, store, k, "wake:park-1", time.Millisecond, live, ok)
		if err != nil || !result.State.Done || result.State.Attempts != 1 || result.Alert {
			t.Fatalf("pass %d: result=%+v err=%v", i, result, err)
		}
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want the first run and one per live wake", calls)
	}
	failing := Key{Machine: "box", Session: "s2"}
	fail := func(context.Context, int) error { calls++; return errors.New("dialog open") }
	if _, err := new(Book).RecoverLive(ctx, store, failing, "wake:park-2", time.Millisecond, true, fail); err == nil || calls != 6 {
		t.Fatalf("failing episode calls=%d err=%v, want three attempts", calls, err)
	}
	if _, err := new(Book).RecoverLive(ctx, store, failing, "wake:park-2", time.Millisecond, true, fail); err == nil || calls != 6 {
		t.Fatalf("a live wake reran a terminal failure: calls=%d err=%v", calls, err)
	}
}

func TestKnownDurableEpisodeOnlyWhileUnresolvedOrFailed(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	var b Book
	known, err := b.Known(ctx, store, k)
	if err != nil || known {
		t.Fatalf("empty history known=%t err=%v", known, err)
	}
	row := State{MachineID: k.Machine, SessionID: k.Session, Generation: "wake:1", Attempts: 1, Done: true, Alerted: true}
	if err := store.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	known, err = b.Known(ctx, store, k)
	if err != nil || known {
		t.Fatalf("successful history known=%t err=%v", known, err)
	}
	row.LastError = "dialog"
	if err := store.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	known, err = b.Known(ctx, store, k)
	if err != nil || !known {
		t.Fatalf("terminal failure known=%t err=%v", known, err)
	}
}

func TestRecoverTerminalFailureSurvivesRestartAndOnlyNewExplicitWakeGetsBudget(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	generation := "wake:park-1"
	calls := 0
	for process := 0; process < 3; process++ {
		if process > 0 {
			row, _, _ := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
			row.NextAttemptAt = time.Now().Add(-time.Second)
			_ = store.PutCodexWakeRecovery(ctx, row)
		}
		processCtx, cancel := context.WithCancel(ctx)
		var b Book
		result, err := b.Recover(processCtx, store, k, generation, time.Hour, func(context.Context, int) error {
			calls++
			if calls < 3 {
				cancel()
			}
			return errors.New("permission dialog")
		})
		cancel()
		if err == nil {
			t.Fatalf("process %d unexpectedly succeeded", process)
		}
		if process < 2 && result.State.Done {
			t.Fatalf("process %d ended before three attempts", process)
		}
		if process == 2 && (!result.Alert || result.State.Attempts != 3) {
			t.Fatalf("terminal result=%+v", result)
		}
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want 3 across restarts", calls)
	}
	var b Book
	if _, err := b.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		t.Fatal("terminal episode retried")
		return nil
	}); err == nil {
		t.Fatal("terminal failure was forgotten")
	}
	next, err := b.RetryGeneration(ctx, store, k, "")
	if err != nil || next != generation+":retry2" {
		t.Fatalf("next generation=%q err=%v", next, err)
	}
}

func TestWaitOfNormalizesNamespacesAndRetrySuffix(t *testing.T) {
	cases := map[string]string{
		"wait:abc12345":                            "wait:abc12345",
		"wake:wait:abc12345":                       "wait:abc12345",
		"wake:park:2026-12-12T03:52:35.123456789Z": "park:2026-12-12T03:52:35.123456789Z",
		"wake:wait:abc12345:retry2":                "wait:abc12345",
		"wait:abc12345:retry3":                     "wait:abc12345",
		"wake:wait:abc12345:retry":                 "wait:abc12345:retry", // no digits: not a retry suffix
		"wake:park:a+wait:b:retry12":               "park:a+wait:b",
	}
	for in, want := range cases {
		if got := WaitOf(in); got != want {
			t.Errorf("WaitOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// Each case is what a process knows when a wake asks for its name: the wait it remembers, the stored row and the wait
// the session is in now.
func TestGenerationNamesTheSessionsCurrentWait(t *testing.T) {
	ctx, k := context.Background(), Key{Machine: "box", Session: "s1"}
	row := func(generation, failure string) State {
		return State{MachineID: k.Machine, SessionID: k.Session, Generation: generation, Attempts: 1, Done: true, LastError: assistantwire.GoalSyncError(failure)}
	}
	for _, tc := range []struct {
		name, remembered string
		row              State
		wait, want       string
	}{
		{"a restart and no row", "", State{}, "park:b", "wake:park:b"},
		{"a restart and another wait's row", "", row("wake:park:a", ""), "park:b", "wake:park:b"},
		{"a restart and another wait's failed row", "", row("wake:park:a:retry3", "busy"), "park:b", "wake:park:b"},
		{"a restart keeps the same wait's retry count", "", row("wake:park:b:retry3", "busy"), "park:b", "wake:park:b:retry3"},
		{"a shared session's joined wait", "park:a", row("wake:park:a", ""), "park:a+wait:b", "wake:park:a+wait:b"},
		{"the remembered retry count stays", "park:b:retry2", row("wake:park:b", "busy"), "park:b", "wake:park:b:retry2"},
		{"a new wait replaces the remembered one", "park:a:retry2", row("wake:park:a:retry2", "busy"), "park:b", "wake:park:b"},
		{"the wait just ended", "park:b", row("wake:park:a", ""), "", "wake:park:b"},
		{"no wait known, the last episode finished", "", row("wake:park:a", ""), "", "wake:manual"},
		{"no wait known, the last episode failed", "", row("wake:park:a", "busy"), "", "wake:park:a"},
	} {
		var b Book
		store := &memoryStore{}
		if tc.remembered != "" {
			b.RememberPark(k, tc.remembered)
		}
		if tc.row.Generation != "" {
			_ = store.PutCodexWakeRecovery(ctx, tc.row)
		}
		got, err := b.Generation(ctx, store, k, tc.wait)
		if err != nil || got != tc.want {
			t.Errorf("%s: Generation = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

// Naming the wait again, for a late pause or the next wake, does not give a failed recovery its count back.
func TestRetryCountSurvivesTheSameWaitAndARestart(t *testing.T) {
	ctx, k, store := context.Background(), Key{Machine: "box", Session: "s1"}, &memoryStore{}
	fail := func(context.Context, int) error { return errors.New("dialog open") }
	b := new(Book)
	for _, want := range []string{"wake:park:a", "wake:park:a:retry2", "wake:park:a:retry3", "wake:park:a:retry4"} {
		b.RememberPark(k, "park:a")
		got, err := b.RetryGeneration(ctx, store, k, "park:a")
		if err != nil || got != want {
			t.Fatalf("generation = %q, %v; want %q", got, err, want)
		}
		if _, err := b.Recover(ctx, store, k, got, time.Microsecond, fail); err == nil {
			t.Fatal("the failing episode succeeded")
		}
		if want == "wake:park:a:retry2" {
			b = new(Book) // the manager restarts
		}
	}
	if got, err := b.RetryGeneration(ctx, store, k, "park:b"); err != nil || got != "wake:park:b" {
		t.Fatalf("a new wait is named %q, %v", got, err)
	}
}

// Only a recovery this process finished, with no pause sent since, says the goal is active.
func TestResumedOnlyUntilTheNextPauseAndInThisProcess(t *testing.T) {
	ctx, k, store := context.Background(), Key{Machine: "box", Session: "s1"}, &memoryStore{}
	ok := func(context.Context, int) error { return nil }
	b := new(Book)
	resume := func() {
		t.Helper()
		if _, err := b.RecoverLive(ctx, store, k, "wake:park:a", time.Microsecond, true, ok); err != nil || !b.Resumed(k, "wake:park:a") {
			t.Fatalf("err=%v resumed=%v after a finished recovery", err, b.Resumed(k, "wake:park:a"))
		}
	}
	resume()
	b.ObserveWait(k, "park:a")
	b.ObserveWait(k, "")
	if !b.Resumed(k, "wake:park:a:retry2") || b.KnownPark(k) {
		t.Fatal("observing the same wait changed what is known of it")
	}
	if b.RememberPark(k, "park:a"); b.Resumed(k, "wake:park:a") {
		t.Fatal("a pause sent after the resume was forgotten")
	}
	resume()
	if b.ObserveWait(k, "park:b"); b.Resumed(k, "wake:park:a") || b.Resumed(k, "wake:park:b") {
		t.Fatal("a new wait kept the old one's outcome")
	}
	if new(Book).Resumed(k, "wake:park:a") {
		t.Fatal("a restarted process claims the resume")
	}
}

// A failure no later attempt can change, such as a terminal that has ended, ends the episode at the attempt that met it
// and alerts at once, also at a later attempt of an episode a restart continued; other failures keep the budget of
// three (#35534). The alert marker keeps the record from alerting again, and a later wake asks the node once more.
func TestRecoverEndsTheEpisodeAtAFinalFailure(t *testing.T) {
	ctx, store, k := context.Background(), &memoryStore{}, Key{Machine: "box", Session: "s1"}
	calls := 0
	ended := func(context.Context, int) error { calls++; return Final(errors.New("terminal finished")) }
	result, err := new(Book).RecoverLive(ctx, store, k, "wake:park:a", time.Millisecond, true, ended)
	if err == nil || calls != 1 || !result.Alert || !result.State.Done || result.State.Attempts != 1 || result.State.LastError != "terminal finished" {
		t.Fatalf("final failure: calls=%d result=%+v err=%v, want one attempt, done and alerting", calls, result, err)
	}
	var b Book
	if err := b.MarkAlerted(ctx, store, result.State); err != nil {
		t.Fatal(err)
	}
	if result, err := b.RecoverLive(ctx, store, k, "wake:park:a", time.Millisecond, true, ended); err == nil || calls != 1 || result.Alert {
		t.Fatalf("the record of a reported final failure: calls=%d result=%+v err=%v", calls, result, err)
	}
	next, err := b.RetryGeneration(ctx, store, k, "park:a")
	if err != nil || next != "wake:park:a:retry2" {
		t.Fatalf("next generation=%q err=%v", next, err)
	}
	if result, err := b.RecoverLive(ctx, store, k, next, time.Millisecond, true, ended); err == nil || calls != 2 || !result.State.Done || result.State.Attempts != 1 {
		t.Fatalf("a later wake: calls=%d result=%+v err=%v, want one more attempt", calls, result, err)
	}

	// The first attempt fails for a while and the caller gives up; after a restart the second finds the terminal ended.
	k = Key{Machine: "box", Session: "s2"}
	first, cancel := context.WithCancel(ctx)
	if _, err := new(Book).RecoverLive(first, store, k, "wake:park:b", time.Hour, true, func(context.Context, int) error {
		cancel()
		return errors.New("dialog open")
	}); err == nil {
		t.Fatal("the failing attempt succeeded")
	}
	row, _, _ := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
	row.NextAttemptAt = time.Now().Add(-time.Second)
	_ = store.PutCodexWakeRecovery(ctx, row)
	calls = 0
	result, err = new(Book).RecoverLive(ctx, store, k, "wake:park:b", time.Millisecond, true, ended)
	if err == nil || calls != 1 || !result.Alert || !result.State.Done || result.State.Attempts != 2 || result.State.LastError != "terminal finished" {
		t.Fatalf("final failure after a restart: calls=%d result=%+v err=%v", calls, result, err)
	}
}
