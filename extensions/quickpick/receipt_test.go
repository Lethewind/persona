package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func receiptStore(t *testing.T, dir string, cfg Config, now func() time.Time) *Store {
	t.Helper()
	st, err := OpenStore(dir, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func receiptProposal(t *testing.T, st *Store) Proposal {
	t.Helper()
	p, err := st.AddProposal(sampleInput(CategoryFocus, "Focus time", 90, nil))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func waitForStatus(t *testing.T, s *Store, id ProposalID, want ProposalStatus) Proposal {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for {
		p, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if p.Status == want {
			return p
		}
		if time.Now().After(until) {
			t.Fatalf("want %s, got %+v", want, p)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestChoiceOnlyUIAndHistory(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.UndoWindowSeconds = 0
			dir := t.TempDir()
			st := receiptStore(t, dir, cfg, time.Now)
			p := receiptProposal(t, st)
			a := &app{store: st, executor: NewExecutor(st, nil, nil), now: time.Now}
			defer a.close()
			lang := langOf(locale)
			v, err := a.renderPage(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale}})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			if v.Sections[0].Items[1].Text != tr(lang, txRecordOnly) {
				t.Fatal("missing record-only notice")
			}
			result, err := a.actPage(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, Action: actApprove + p.ID.String()}})
			if err != nil || result.Toast != tr(lang, txRecorded) {
				t.Fatalf("approval: %+v %v", result, err)
			}
			got := waitForStatus(t, st, p.ID, StatusFailed)
			if got.Decision != DecisionApprove || got.ErrorMessage != noExecutor || got.ResultSummary != "" {
				t.Fatalf("choice: %+v", got)
			}
			history := a.historySections(lang)
			if history[0].Items[0].Badge.Text != tr(lang, txNotRun) {
				t.Fatal("expected not run in history")
			}
			reopened := receiptStore(t, dir, cfg, time.Now)
			_, stats, _, err := reopened.Deck()
			if err != nil || stats.ApprovedCount != 1 || stats.SavedMins != 0 {
				t.Fatalf("stats: %+v %v", stats, err)
			}
			if got := reopened.History(DecisionApprove, 1); len(got) != 1 || got[0].Status != StatusFailed {
				t.Fatalf("history: %+v", got)
			}
		})
	}
}

func TestRestartPreservesOnlyRemainingUndo(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	clock := newFakeClock(time.Now())
	st := receiptStore(t, dir, cfg, clock.Now)
	p := receiptProposal(t, st)
	before := NewExecutor(st, nil, nil)
	first, err := before.Decide(p.ID, DecisionApprove, "first", "")
	if err != nil {
		t.Fatal(err)
	}
	before.Close()
	if first.Proposal.UndoUntil == nil || first.Proposal.UndoUntil.Sub(clock.Now()) != 5*time.Second {
		t.Fatal("wrong default deadline")
	}
	cfg.UndoWindowSeconds = 30
	clock.Advance(4 * time.Second)
	reopened := receiptStore(t, dir, cfg, clock.Now)
	var calls atomic.Int32
	after := NewExecutor(reopened, func(context.Context, Proposal) (string, error) {
		calls.Add(1)
		return "unexpected", nil
	}, nil)
	defer after.Close()
	retry, err := after.Decide(p.ID, DecisionApprove, "first", "")
	if err != nil || !retry.Idempotent || !retry.Proposal.UndoUntil.Equal(*first.Proposal.UndoUntil) {
		t.Fatalf("replay: %+v %v", retry, err)
	}
	if _, err := after.Decide(p.ID, DecisionReject, "first", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("conflicting key: %v", err)
	}
	if _, err := after.Undo(p.ID); err != nil {
		t.Fatal(err)
	}
	stale := receiptStore(t, dir, cfg, clock.Now)
	if _, err := stale.ApplyDecision(p.ID, DecisionApprove, "first", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("replayed after undo: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("restart dispatched work")
	}
}

func TestRecoveryNeverResumesApproval(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	later := now.Add(70 * time.Millisecond)
	past := now.Add(-time.Second)
	var rows []Proposal
	for _, s := range []ProposalStatus{StatusQueued, StatusRunning, StatusUndoWait, StatusUndoWait, StatusDone, StatusDone} {
		rows = append(rows, Proposal{ID: ProposalID("qp_" + string(rune('a'+len(rows)))), Category: CategoryFocus, RiskLevel: RiskLow, Status: s, Decision: DecisionApprove, DecisionID: "known", ExecSpec: ExecSpec{Tool: "example.run", Target: "fixture"}, SavedMins: 4})
	}
	rows[2].UndoUntil, rows[3].UndoUntil = &past, &later
	rows[4].ResultSummary = "dispatched example.run on fixture"
	rows[5].ResultSummary = "confirmed result"
	if err := atomicWriteJSON(filepath.Join(dir, proposalsFileName), persistedProposals{Proposals: rows}); err != nil {
		t.Fatal(err)
	}
	st := receiptStore(t, dir, DefaultConfig(), time.Now)
	var calls atomic.Int32
	ex := NewExecutor(st, func(context.Context, Proposal) (string, error) { calls.Add(1); return "unexpected", nil }, nil)
	defer ex.Close()
	for _, row := range rows[:5] {
		p := waitForStatus(t, st, row.ID, StatusFailed)
		if p.ResultSummary != "" || p.ErrorMessage == "" || p.UndoUntil != nil {
			t.Fatalf("unverified approval: %+v", p)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("restart dispatched approval")
	}
	_, stats, _, err := st.Deck()
	if err != nil || stats.SavedMins != 4 {
		t.Fatalf("saved time: %+v %v", stats, err)
	}
	if got, err := st.Get(rows[5].ID); err != nil || got.Status != StatusDone || got.ResultSummary != "confirmed result" {
		t.Fatalf("lost confirmed result: %+v %v", got, err)
	}
}

func TestNoConfirmationNoCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, summary string
		err           error
	}{
		{"denied", "unused", errors.New("declined")},
		{"missing receipt", " ", nil},
		{"placeholder", "dispatched example.run on target-1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.UndoWindowSeconds = 0
			st := receiptStore(t, t.TempDir(), cfg, time.Now)
			p := receiptProposal(t, st)
			var calls atomic.Int32
			ex := NewExecutor(st, func(context.Context, Proposal) (string, error) { calls.Add(1); return tc.summary, tc.err }, nil)
			defer ex.Close()
			routes := (&app{store: st, executor: ex}).routes()
			for i := 0; i < 2; i++ {
				rec := httptest.NewRecorder()
				routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+p.ID.String()+"/decide", strings.NewReader(`{"decision":"approve","decision_id":"same"}`)))
				if rec.Code != http.StatusOK {
					t.Fatalf("request %d: %s", i, rec.Body)
				}
				result := waitForStatus(t, st, p.ID, StatusFailed)
				if result.ResultSummary != "" || result.ErrorMessage == "" || calls.Load() != 1 {
					t.Fatalf("result: %+v calls=%d", result, calls.Load())
				}
			}
		})
	}
}

func TestReceiptPersistenceErrorNeverShowsDone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 0
	st := receiptStore(t, t.TempDir(), cfg, time.Now)
	p := receiptProposal(t, st)
	result, err := st.ApplyDecision(p.ID, DecisionApprove, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	running, err := st.transitionExecution(result.Proposal, StatusRunning, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// An ordinary fixture file in place of the storage directory makes saving fail.
	path := filepath.Join(st.dir, "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	st.dir = path
	if _, err := st.transitionExecution(running, StatusDone, "confirmed", ""); err == nil {
		t.Fatal("expected write failure")
	}
	got, err := st.Get(p.ID)
	if err != nil || got.Status == StatusDone || got.ResultSummary != "" {
		t.Fatalf("unpersisted receipt: %+v %v", got, err)
	}
}

func TestChoiceRequiresSaveAndShowsUndo(t *testing.T) {
	clock := newFakeClock(time.Now())
	dir := t.TempDir()
	st := receiptStore(t, dir, DefaultConfig(), clock.Now)
	input := sampleInput(CategoryFocus, "Schedule", 90, nil)
	input.RiskLevel = RiskMedium
	p, err := st.AddProposal(input)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{store: st, executor: NewExecutor(st, nil, nil), now: clock.Now}
	defer a.close()
	if _, err := a.executor.Decide(p.ID, DecisionDefer, "later", "wait"); err != nil {
		t.Fatal(err)
	}
	lang := langOf("en")
	button := a.deferredSections(lang)[0].Items[1]
	if button.Action.Confirm != tr(lang, txRecordConfirm) || button.Title != tr(lang, txRecord) {
		t.Fatal("approval must explain record-only behavior")
	}
	req := &ext.UIRequest{UIParams: wire.UIParams{Action: button.Action.ID, Locale: "en", State: ext.EncodeState(pageState{Tab: "deferred"})}}
	st.dir = filepath.Join(dir, "missing")
	if result, err := a.actPage(t.Context(), req); err == nil || result != nil {
		t.Fatalf("unsaved approval: %+v %v", result, err)
	}
	st.dir = dir
	if current, err := st.Get(p.ID); err != nil || current.Status != StatusDeferred {
		t.Fatalf("lost deferred proposal: %+v %v", current, err)
	}
	result, err := a.actPage(t.Context(), req)
	if err != nil || result.Toast != tr(lang, txRecorded) || result.View.Sections[1].Key != "undo_banner" {
		t.Fatalf("missing approval or undo: %+v %v", result, err)
	}
	clock.Advance(5 * time.Second)
	if _, err := a.executor.Undo(p.ID); !errors.Is(err, ErrAlreadyExecuting) {
		t.Fatalf("accepted undo on deadline: %v", err)
	}
	if a.historySections(lang)[0].Items[0].Badge.Text == tr(lang, txUndoBannerTitle) {
		t.Fatal("expired undo shown as available")
	}
}

// Fail a write in the original worker, then repair storage without restarting
// the extension. Only the terminal write can be retried, never the action.
func TestRecoverExecutionSaveWithoutReplay(t *testing.T) {
	for _, tc := range []struct {
		name                string
		window              int
		hasRunner, afterRun bool
		stalled, want       ProposalStatus
		detail              string
	}{
		{"undo deadline", 5, true, false, StatusUndoWait, StatusFailed, interrupted},
		{"queued", 0, true, false, StatusQueued, StatusFailed, interrupted},
		{"record only", 0, false, false, StatusQueued, StatusFailed, noExecutor},
		{"receipt", 0, true, true, StatusRunning, StatusDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := DefaultConfig()
			cfg.UndoWindowSeconds = tc.window
			clock := newFakeClock(time.Now())
			st := receiptStore(t, dir, cfg, clock.Now)
			p := receiptProposal(t, st)
			var blocked atomic.Bool
			setBlocked := func(on bool) {
				st.mu.Lock()
				defer st.mu.Unlock()
				st.dir = dir
				if on {
					st.dir = filepath.Join(dir, "missing")
				}
				blocked.Store(on)
			}
			var calls atomic.Int32
			var runner Runner
			if tc.hasRunner {
				runner = func(context.Context, Proposal) (string, error) {
					calls.Add(1)
					setBlocked(true)
					return "confirmed", nil
				}
			}
			failed := make(chan struct{}, 1)
			ex := NewExecutor(st, runner, func() {
				if blocked.Load() {
					select {
					case failed <- struct{}{}:
					default:
					}
				}
			})
			defer ex.Close()
			// Start the normal timer with the decision already persisted. The
			// synthetic clock makes the five-second boundary deterministic.
			res, err := st.ApplyDecision(p.ID, DecisionApprove, "same", "")
			if err != nil {
				t.Fatal(err)
			}
			if !tc.afterRun {
				setBlocked(true)
			}
			clock.Advance(time.Duration(tc.window) * time.Second)
			ex.mu.Lock()
			ex.scheduleLocked(res.Proposal, false)
			ex.mu.Unlock()
			select {
			case <-failed:
			case <-time.After(2 * time.Second):
				t.Fatal("expected a persistence failure")
			}
			retry, err := ex.Decide(p.ID, DecisionApprove, "same", "")
			if err != nil || !retry.Idempotent || retry.Proposal.Status != tc.stalled || retry.Proposal.ResultSummary != "" {
				t.Fatalf("during outage: %+v %v", retry, err)
			}
			setBlocked(false)
			got := waitForStatus(t, st, p.ID, tc.want)
			ex.Close()
			if got.ErrorMessage != tc.detail || got.UndoUntil != nil || tc.afterRun && got.ResultSummary != "confirmed" {
				t.Fatalf("unexpected recovery: %+v", got)
			}
			if tc.afterRun && calls.Load() != 1 || !tc.afterRun && calls.Load() != 0 {
				t.Fatalf("dispatch count %d", calls.Load())
			}
			reopened := receiptStore(t, dir, cfg, clock.Now)
			saved, err := reopened.Get(p.ID)
			if err != nil || saved.Status != got.Status || saved.ResultSummary != got.ResultSummary || saved.ErrorMessage != got.ErrorMessage {
				t.Fatalf("not durable: %+v %v", saved, err)
			}
			if tc.want == StatusFailed {
				if _, err := reopened.Requeue(p.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSupersededDecisionsStayPrivateAndCannotReturn(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(time.Now())
	cfg := DefaultConfig()
	st := receiptStore(t, dir, cfg, clock.Now)
	expiry := clock.Now().Add(time.Minute)
	p, err := st.AddProposal(sampleInput(CategoryFocus, "Focus", 90, &expiry))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionApprove, "old-choice", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Undo(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionDefer, "new-choice", "later"); err != nil {
		t.Fatal(err)
	}
	st = receiptStore(t, dir, cfg, clock.Now)
	if _, err := st.ApplyDecision(p.ID, DecisionApprove, "old-choice", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("stale retry replaced a newer choice: %v", err)
	}
	history := st.History("", 10)
	if len(history) != 1 || history[0].Status != StatusDeferred || history[0].DecisionID != "new-choice" {
		t.Fatalf("history: %+v", history)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionApprove, "other-choice", "later"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Undo(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionDefer, "new-choice", "later"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("older defer returned after undo: %v", err)
	}
	other := receiptProposal(t, st)
	if _, err := st.ApplyDecision(other.ID, DecisionReject, "old-choice", ""); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if _, _, _, err := st.Deck(); err != nil {
		t.Fatal(err)
	}
	st = receiptStore(t, dir, cfg, clock.Now)
	expired, err := st.Get(p.ID)
	if err != nil || expired.Status != StatusExpired || expired.Decision != "" || expired.DecisionID != "" || len(st.retired[p.ID]) != 0 {
		t.Fatalf("retained cancelled identifiers after expiry: %+v %v", expired, err)
	}
}
