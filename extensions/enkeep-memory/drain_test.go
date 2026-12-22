package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestDrainProtocolExttestRoundTripAndInvalidAction verifies the top-level "drain"
// RPC contract end-to-end through exttest (schema-validated drain/status/resume) and
// confirms invalid actions/timeouts return invalid_params at both SDK and handler layers.
func TestDrainProtocolExttestRoundTripAndInvalidAction(t *testing.T) {
	a := newApp()
	a.rb = rulebook.NewService(nil, nil, time.UTC)
	h := exttest.Start(t, manifest, exttest.Serve(t, program(a)))

	var st wire.DrainResult
	if err := h.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionStatus}, &st); err != nil {
		t.Fatalf("drain status (initial): %v", err)
	}
	if st.Drained || st.SafeToCutover {
		t.Fatalf("initial status = %+v, want active (not drained/safe)", st)
	}
	if !strings.Contains(st.Detail, "phase=active") {
		t.Fatalf("initial detail = %q, want phase=active", st.Detail)
	}

	var dr wire.DrainResult
	if err := h.Call(wire.MethodDrain, wire.DrainParams{
		Action:    wire.DrainActionDrain,
		TimeoutMS: 2000,
		Reason:    "cutover",
	}, &dr); err != nil {
		t.Fatalf("drain start: %v", err)
	}
	if !dr.Drained || !dr.SafeToCutover || dr.Committing || dr.EstimatedDrainMS != 0 {
		t.Fatalf("drain result = %+v, want drained=true safe_to_cutover=true committing=false est=0", dr)
	}

	// Idempotent second drain fast-returns drained.
	var dr2 wire.DrainResult
	if err := h.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 500}, &dr2); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	if !dr2.Drained || !dr2.SafeToCutover {
		t.Fatalf("second drain = %+v, want drained+safe", dr2)
	}

	var st2 wire.DrainResult
	if err := h.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionStatus}, &st2); err != nil {
		t.Fatalf("drain status (after drain): %v", err)
	}
	if !st2.Drained || !st2.SafeToCutover {
		t.Fatalf("status after drain = %+v, want drained+safe", st2)
	}

	var rs wire.DrainResult
	if err := h.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionResume}, &rs); err != nil {
		t.Fatalf("drain resume: %v", err)
	}
	if !rs.Resumed || rs.Drained || rs.SafeToCutover {
		t.Fatalf("resume result = %+v, want resumed=true drained=false safe=false", rs)
	}

	// Handler-level invalid_params check.
	for _, bad := range []wire.DrainParams{
		{Action: "bogus"},
		{Action: ""},
		{Action: wire.DrainActionDrain, TimeoutMS: -5},
	} {
		_, err := a.handleDrain(context.Background(), bad)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("handleDrain(%+v) err = %v, want *ext.Error(invalid_params)", bad, err)
		}
	}

	// Wire-level invalid_params check over raw JSON-lines pipe against ext.Program.Drain.
	a2 := newApp()
	a2.rb = rulebook.NewService(nil, nil, time.UTC)
	run := exttest.Serve(t, program(a2))
	defer run.ToProgram.Close()
	br := bufio.NewReader(run.FromProgram)

	sendRPC := func(id string, method string, params any) map[string]any {
		t.Helper()
		b, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.ToProgram.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read rpc reply for %s: %v", method, err)
			}
			var msg map[string]any
			if err := json.Unmarshal(line, &msg); err != nil {
				t.Fatal(err)
			}
			if gotID, ok := msg["id"].(string); ok && gotID == id {
				return msg
			}
		}
	}

	initReply := sendRPC("1", "initialize", map[string]any{
		"protocol":  ext.Protocol,
		"extension": map[string]any{"id": "enkeep-memory", "version": "0.7.61", "data_dir": t.TempDir()},
		"hub":       map[string]any{"version": "20261220", "timezone": "UTC", "locale": "en"},
	})
	if initReply["error"] != nil {
		t.Fatalf("raw initialize error: %v", initReply["error"])
	}
	badReply := sendRPC("2", "drain", map[string]any{"action": "unknown_action"})
	errObj, _ := badReply["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("expected invalid_params error for unknown_action, got %v", badReply)
	}
	if codeStr, _ := errObj["code"].(string); codeStr != "invalid_params" {
		rawErr, _ := json.Marshal(errObj)
		if !strings.Contains(string(rawErr), "invalid_params") {
			t.Fatalf("expected invalid_params in error payload, got %s", rawErr)
		}
	}
	_ = run.ToProgram.Close()
	a2.Close()
}

type blockingDrainModel struct {
	entered chan struct{}
	once    sync.Once
	step    string // optional filter: block only when req.Step == step (empty blocks all)
}

func (m *blockingDrainModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if m.step != "" && req.Step != m.step {
		return model.Response{Text: `{}`}, nil
	}
	m.once.Do(func() { close(m.entered) })
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return model.Response{}, ctx.Err()
	case <-timer.C:
		return model.Response{Text: `{}`}, nil
	}
}

// TestDrainBoundedConvergenceUnderLongModelCalls verifies that 60s-blocked model calls in
// Daily S2, Weekly S10, and History Lane are actively canceled on drain and converge in <1.5s.
func TestDrainBoundedConvergenceUnderLongModelCalls(t *testing.T) {
	t.Run("daily_s2", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		day := "2026-12-03"
		now := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
		src := makeV07PR4AppFixture(t, "persona-app", "Synthetic Assistant", day,
			"- 09:00 "+norm.Me+": Always label every synthetic batch clearly before shipping.")
		bm := &blockingDrainModel{entered: make(chan struct{}), step: "daily"}
		a := newApp()
		a.c = &curate.Curator{
			Src:   src,
			Model: bm,
			St:    st,
			Cfg:   curate.Defaults(),
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &curate.Live{},
		}
		st.Lock()
		a.c.Publish()
		st.Unlock()
		defer a.Close()

		if !a.start(context.Background(), "daily", day) {
			t.Fatal("failed to start daily pass")
		}
		select {
		case <-bm.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("daily pass did not reach S2 model call")
		}

		t0 := time.Now()
		res, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 5000,
			Reason:    "cutover",
		})
		elapsed := time.Since(t0)
		if err != nil {
			t.Fatalf("handleDrain: %v", err)
		}
		if !res.Drained || !res.SafeToCutover {
			t.Fatalf("daily drain result = %+v (elapsed=%s), want drained+safe", res, elapsed)
		}
		if elapsed >= 1500*time.Millisecond {
			t.Fatalf("daily drain converged too slowly: %s (want < 1.5s)", elapsed)
		}
	})

	t.Run("weekly_s10", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		pA := "person:synth-alpha"
		st.Lock()
		st.S.Contacts[pA] = &entry.Contact{
			Person: pA,
			Name:   "Contact Alpha",
			Ties:   map[string]int{people.TieDM: 3},
			Score:  9,
			First:  "2026-11-01",
			Last:   "2026-11-05",
		}
		st.S.Entries["act-1"] = &entry.Entry{
			ID:     "act-1",
			Facet:  entry.People,
			Grain:  entry.Action,
			Person: pA,
			Part:   entry.PartFact,
			Type:   "role",
			Text:   "Synthetic operations lead",
			Status: entry.Stable,
			First:  "2026-11-02",
			Last:   "2026-11-02",
			Count:  1,
			Evidence: []entry.Evidence{{
				Ref: "chats/g1", Day: "2026-11-02", Quote: "Leads weekly operations.", Who: pA,
			}},
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()

		bm := &blockingDrainModel{entered: make(chan struct{}), step: "cards"}
		a := newApp()
		a.c = &curate.Curator{
			Model: bm,
			St:    st,
			Cfg:   curate.Defaults(),
			Loc:   time.UTC,
			Now:   func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) },
			Live:  &curate.Live{},
			Cards: curate.PeopleCards{},
		}
		st.Lock()
		a.c.Publish()
		st.Unlock()
		defer a.Close()

		if !a.start(context.Background(), "weekly", "2026-W45") {
			t.Fatal("failed to start weekly pass")
		}
		select {
		case <-bm.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("weekly pass did not reach S10 cards call")
		}

		t0 := time.Now()
		res, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 5000,
			Reason:    "cutover",
		})
		elapsed := time.Since(t0)
		if err != nil {
			t.Fatalf("handleDrain weekly: %v", err)
		}
		if !res.Drained || !res.SafeToCutover {
			t.Fatalf("weekly drain result = %+v (elapsed=%s), want drained+safe", res, elapsed)
		}
		if elapsed >= 1500*time.Millisecond {
			t.Fatalf("weekly drain converged too slowly: %s (want < 1.5s)", elapsed)
		}
		cp, lerr := curate.LoadWeeklyCheckpoint(dir)
		if lerr != nil || cp == nil {
			t.Fatalf("expected persisted weekly checkpoint after cancel, got %+v, %v", cp, lerr)
		}
		if cp.Counts["cards_errors"] != 0 {
			t.Fatalf("weekly checkpoint cards_errors = %d, want 0", cp.Counts["cards_errors"])
		}
	})

	t.Run("history_lane", func(t *testing.T) {
		a, _ := newQueuedH2App(t, curate.HistoryModePilot)
		defer a.Close()
		cfg := a.cfg()
		cfg.HistoryLane.PilotMonths = []string{"2025-06"}
		a.c.Cfg = cfg

		entered := make(chan struct{})
		var once sync.Once
		a.histSeams = &historyRunSeams{
			Caller: &drainBlockingHistoryCaller{
				fn: func(ctx context.Context, _ history.ContractRequest) (string, error) {
					once.Do(func() { close(entered) })
					timer := time.NewTimer(60 * time.Second)
					defer timer.Stop()
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-timer.C:
						return wiringSynthAnswer, nil
					}
				},
			},
		}
		a.histMu.Lock()
		a.histLastDiscover = time.Now()
		a.histMu.Unlock()

		a.maybeRunHistory(context.Background())
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("history lane round did not enter caller")
		}

		t0 := time.Now()
		res, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 5000,
			Reason:    "cutover",
		})
		elapsed := time.Since(t0)
		if err != nil {
			t.Fatalf("handleDrain history: %v", err)
		}
		if !res.Drained || !res.SafeToCutover {
			t.Fatalf("history drain result = %+v (elapsed=%s), want drained+safe", res, elapsed)
		}
		if elapsed >= 1500*time.Millisecond {
			t.Fatalf("history drain converged too slowly: %s (want < 1.5s)", elapsed)
		}
	})
}

type drainBlockingHistoryCaller struct {
	fn func(ctx context.Context, req history.ContractRequest) (string, error)
}

func (c *drainBlockingHistoryCaller) CallContract(ctx context.Context, req history.ContractRequest) (string, error) {
	return c.fn(ctx, req)
}

// TestDrainWriteCriticalSectionGuardNonBlockingStatus verifies that holding Store.saveMu
// during disk persistence never blocks action="status", reports Committing=true /
// SafeToCutover=false, and flips to SafeToCutover=true immediately once the save completes.
func TestDrainWriteCriticalSectionGuardNonBlockingStatus(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	enteredWrite := make(chan struct{})
	releaseWrite := make(chan struct{})
	var hookOnce sync.Once
	st.BeforeStateWriteHook = func() error {
		hookOnce.Do(func() { close(enteredWrite) })
		<-releaseWrite
		return nil
	}

	saveDone := make(chan error, 1)
	go func() {
		st.Lock()
		st.S.Entries["e-guard"] = &entry.Entry{
			ID: "e-guard", Facet: entry.Interaction, Grain: entry.Action,
			Type: "rule", Text: "Synthetic guard rule", Status: entry.Stable,
			First: "2026-12-01", Last: "2026-12-01",
		}
		err := st.Save()
		st.Unlock()
		saveDone <- err
	}()

	select {
	case <-enteredWrite:
	case <-time.After(3 * time.Second):
		t.Fatal("save did not reach BeforeStateWriteHook")
	}

	// Trigger drain with short initial wait; must return intermediate committing state with nil error.
	res, err := a.handleDrain(context.Background(), wire.DrainParams{
		Action:    wire.DrainActionDrain,
		TimeoutMS: 50,
		Reason:    "cutover",
	})
	if err != nil {
		t.Fatalf("handleDrain during write: %v", err)
	}
	if !res.Committing || res.SafeToCutover || res.Drained {
		t.Fatalf("drain during save = %+v, want committing=true safe=false drained=false", res)
	}

	// Concurrent status polling must be zero-blocking even while saveMu and st.mu are held.
	statusStart := time.Now()
	stRes, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
	statusElapsed := time.Since(statusStart)
	if err != nil {
		t.Fatalf("status during write: %v", err)
	}
	if statusElapsed > 100*time.Millisecond {
		t.Fatalf("status blocked for %s while saveMu held", statusElapsed)
	}
	if !stRes.Committing || stRes.SafeToCutover || stRes.Drained {
		t.Fatalf("status during save = %+v, want committing=true safe=false drained=false", stRes)
	}
	if !strings.Contains(stRes.Detail, "saves=1") {
		t.Fatalf("status detail = %q, want saves=1", stRes.Detail)
	}

	// Release the disk write; status must converge immediately to safe_to_cutover=true.
	close(releaseWrite)
	if serr := <-saveDone; serr != nil {
		t.Fatalf("Save: %v", serr)
	}
	st.BeforeStateWriteHook = nil

	deadline := time.Now().Add(2 * time.Second)
	for {
		after, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("status after write: %v", err)
		}
		if after.Drained && after.SafeToCutover && !after.Committing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status did not converge to safe_to_cutover=true after save release: %+v", after)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestDrainResumeIdempotencyEpochOrderingAndPauseOrthogonality verifies:
//   - resume on already-active app returns Resumed=true idempotently;
//   - pause_background=true is strictly orthogonal to drain/resume;
//   - an in-flight drain monitor superseded by resume (epoch bump) cannot flip phase back to drained;
//   - resume after Close() returns Resumed=false and a clear error.
func TestDrainResumeIdempotencyEpochOrderingAndPauseOrthogonality(t *testing.T) {
	a, st := toolApp(t)

	// 1. Idempotent resume while already active.
	r0, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	if err != nil || !r0.Resumed || r0.Drained || r0.SafeToCutover {
		t.Fatalf("resume when active = %+v, %v; want resumed=true nil err", r0, err)
	}

	// 2. pause_background=true stays true across drain -> resume.
	a.SetPauseBackground(true)
	if !a.backgroundPaused() {
		t.Fatal("expected pause_background=true")
	}
	d1, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 500})
	if err != nil || !d1.Drained || !d1.SafeToCutover {
		t.Fatalf("drain with pause_background=true = %+v, %v", d1, err)
	}
	r1, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	if err != nil || !r1.Resumed {
		t.Fatalf("resume with pause_background=true = %+v, %v", r1, err)
	}
	if !a.backgroundPaused() {
		t.Fatal("resume must never mutate user pause_background=true")
	}
	a.SetPauseBackground(false)

	// 3. Epoch out-of-order guard: hold a save while drain starts, issue resume before save ends,
	// then release the save and confirm the stale drain monitor never flips phase to drained.
	releaseSave := st.BeginInFlightSave()
	d2, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 30})
	if err != nil || d2.Drained || !d2.Committing {
		t.Fatalf("drain with held save = %+v, %v", d2, err)
	}
	r2, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	if err != nil || !r2.Resumed {
		t.Fatalf("concurrent resume = %+v, %v", r2, err)
	}
	releaseSave()
	time.Sleep(40 * time.Millisecond)

	s2, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil {
		t.Fatalf("status after stale drain release: %v", err)
	}
	if s2.Drained || s2.SafeToCutover || !strings.Contains(s2.Detail, "phase=active") {
		t.Fatalf("stale drain overwrote resume! status = %+v", s2)
	}

	// 4. resume after Close() fails cleanly with Resumed=false.
	a.Close()
	rClosed, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	if err == nil || rClosed.Resumed {
		t.Fatalf("resume after Close() = %+v, %v; want error and Resumed=false", rClosed, err)
	}
}

type countingProfileHub struct {
	hubapi.None
	profileChecks atomic.Int32
}

func (h *countingProfileHub) SupportsPersonProfiles(context.Context) (bool, error) {
	h.profileChecks.Add(1)
	return false, nil
}

// TestDrainBlocksTickJumpTheGun verifies that tick() returns immediately while draining so
// retryAfterPause, releaseProfiles, TryStartBackfill, scheduleFast, and maybeRunHistory all execute 0 times.
func TestDrainBlocksTickJumpTheGun(t *testing.T) {
	a, st := newQueuedH2App(t, curate.HistoryModeShadow)
	defer a.Close()

	cfg := a.cfg()
	cfg.BackfillDays = 7
	cfg.FastMinutes = 1
	cfg.DailyAt = "00:01"
	a.c.Cfg = cfg

	hubStub := &countingProfileHub{}
	a.c.Hub = hubStub
	a.c.Now = func() time.Time { return time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC) }

	a.mu.Lock()
	a.paused = []string{"2026-12-09"}
	a.tried = []string{"2026-12-09"}
	a.lastFast = time.Time{}
	a.mu.Unlock()

	var fastCalls, passCalls, histCalls atomic.Int32
	a.fastRun = func(context.Context) error {
		fastCalls.Add(1)
		return nil
	}
	a.startPassForTest = func(_ context.Context, _, _ string) bool {
		passCalls.Add(1)
		return true
	}
	a.histSeams = &historyRunSeams{
		Caller: &drainBlockingHistoryCaller{
			fn: func(context.Context, history.ContractRequest) (string, error) {
				histCalls.Add(1)
				return wiringSynthAnswer, nil
			},
		},
	}

	dr, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 1000})
	if err != nil || !dr.Drained || !dr.SafeToCutover {
		t.Fatalf("drain = %+v, %v", dr, err)
	}

	// Trigger tick and history scheduler multiple times while drained.
	for range 3 {
		a.tick(context.Background())
		a.maybeRunHistory(context.Background())
	}
	time.Sleep(30 * time.Millisecond)

	if fastCalls.Load() != 0 {
		t.Fatalf("fastRun invoked %d times while draining", fastCalls.Load())
	}
	if passCalls.Load() != 0 {
		t.Fatalf("startPass invoked %d times while draining", passCalls.Load())
	}
	if histCalls.Load() != 0 {
		t.Fatalf("history lane invoked %d times while draining", histCalls.Load())
	}
	if hubStub.profileChecks.Load() != 0 {
		t.Fatalf("releaseProfiles invoked %d times while draining", hubStub.profileChecks.Load())
	}
	a.mu.Lock()
	pausedLeft := len(a.paused)
	a.mu.Unlock()
	if pausedLeft != 1 {
		t.Fatalf("retryAfterPause mutated a.paused while draining: len=%d, want 1", pausedLeft)
	}
	st.Lock()
	bf := st.S.Backfill
	st.Unlock()
	if bf != nil {
		t.Fatalf("TryStartBackfill initialized Backfill while draining: %+v", bf)
	}
}

// TestDrainHistoryLaneZeroLossAndLiveDeltaResume verifies:
//   - history_lane flushes committed units via flushHistoryOnDrain() with zero data loss and consistent sidecars;
//   - LiveDelta pauses on drain without closing deltaCloseCh and resumes cleanly after action="resume".
func TestDrainHistoryLaneZeroLossAndLiveDeltaResume(t *testing.T) {
	t.Run("history_zero_loss", func(t *testing.T) {
		a, st := newQueuedH2App(t, curate.HistoryModePilot)
		defer a.Close()

		// Enqueue a second synthetic history unit so unit 1 commits and unit 2 blocks on ctx.Done().
		hs, err := history.Open(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		item2 := history.QueueItem{
			Chat: "h2-open-dm", Day: "2025-06-14", Fingerprint: "fp-wiring-2",
			Era: history.EraHistory, Source: "synth-im", Batch: "wiring-test",
			EnqueuedAt: "2026-12-01T00:00:01Z", Kind: history.QueueKindEnqueued,
		}
		if _, err := hs.TypedQueue().EnqueueIfNew(item2); err != nil {
			t.Fatalf("enqueue second item: %v", err)
		}

		// Force sequential concurrency=1 so unit 1 completes before unit 2 starts.
		cfg := a.cfg()
		cfg.HistoryLane.MaxConcurrency = 1
		cfg.HistoryLane.PilotMonths = []string{"2025-06"}
		a.c.Cfg = cfg
		a.histMu.Lock()
		a.histLastDiscover = time.Now()
		a.histMu.Unlock()

		unit2Entered := make(chan struct{})
		var calls atomic.Int32
		a.histSeams = &historyRunSeams{
			Caller: &drainBlockingHistoryCaller{
				fn: func(ctx context.Context, _ history.ContractRequest) (string, error) {
					n := calls.Add(1)
					if n == 1 {
						return wiringSynthAnswer, nil
					}
					close(unit2Entered)
					<-ctx.Done()
					return "", ctx.Err()
				},
			},
		}

		a.maybeRunHistory(context.Background())
		select {
		case <-unit2Entered:
		case <-time.After(5 * time.Second):
			t.Fatal("history lane did not reach unit 2")
		}

		dr, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 5000,
			Reason:    "cutover",
		})
		if err != nil || !dr.Drained || !dr.SafeToCutover {
			t.Fatalf("history drain = %+v, %v", dr, err)
		}

		// Re-open the store from disk to verify unit 1's entry was durably persisted with zero loss.
		reopened, err := store.Open(st.Dir)
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		defer reopened.Close()
		found := 0
		for _, e := range reopened.S.Entries {
			if e != nil && strings.Contains(e.Text, "blue can") {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("reopened store has %d history entries matching unit 1, want 1", found)
		}
	})

	t.Run("livedelta_resumes_after_drain", func(t *testing.T) {
		a, st := toolApp(t)
		defer a.Close()

		entryID := "e-ld-drain"
		st.Lock()
		st.S.Entries[entryID] = &entry.Entry{
			ID: entryID, Facet: entry.Interaction, Grain: entry.Action,
			Type: "rule", Text: "Synthetic live-delta rule", Status: entry.Stable,
			First: "2026-12-01", Last: "2026-12-01", Count: 2,
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		a.c.Publish()
		// Keep store locked so initial scheduleLiveDeltaDrain worker spins waiting for lock.
		if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
			Kind:      store.LiveDeltaMarkWrong,
			At:        "2026-12-02T00:00:00Z",
			Day:       "2026-12-02",
			TargetIDs: []string{entryID},
			MarkedBy:  "user",
			Reason:    "synthetic drain test",
		}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		a.scheduleLiveDeltaDrain()

		// Drain must pause and converge the LiveDelta worker without closing deltaCloseCh.
		dr, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 2000,
			Reason:    "cutover",
		})
		st.Unlock()
		if err != nil || !dr.Drained || !dr.SafeToCutover {
			t.Fatalf("drain with active LiveDelta worker = %+v, %v", dr, err)
		}

		// deltaCloseCh must remain open so resume can restart draining.
		a.deltaDrainMu.Lock()
		closeCh := a.deltaCloseCh
		closedFlag := a.deltaDrainClosed
		a.deltaDrainMu.Unlock()
		if closedFlag {
			t.Fatal("drain set deltaDrainClosed=true; only Close() may close it")
		}
		if closeCh != nil {
			select {
			case <-closeCh:
				t.Fatal("drain closed deltaCloseCh; LiveDelta would be permanently broken after resume")
			default:
			}
		}

		// Pending LiveDelta remains queued while drained; resume must restart worker and persist it.
		pendingBefore, _ := st.LiveDelta().PendingUpTo()
		if len(pendingBefore) == 0 {
			t.Fatal("expected pending LiveDelta event to remain queued until resume")
		}

		rs, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		if err != nil || !rs.Resumed {
			t.Fatalf("resume = %+v, %v", rs, err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for {
			rem, _ := st.LiveDelta().PendingUpTo()
			if len(rem) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("LiveDelta did not resume draining after action=resume; remaining=%d", len(rem))
			}
			time.Sleep(15 * time.Millisecond)
		}
		st.Lock()
		got := st.S.Entries[entryID]
		st.Unlock()
		if got == nil || len(got.Verdicts) == 0 || got.Verdicts[len(got.Verdicts)-1].Mark != "wrong" {
			t.Fatalf("entry after resumed LiveDelta drain = %+v, want latest verdict mark=wrong", got)
		}
	})
}

// TestDrainConcurrentStressRace hammers drain/status/resume/Close concurrently with read RPCs
// (memory.entries, memory.tension_brief) and write events (kb.forgotten, kb.changed) under -race.
func TestDrainConcurrentStressRace(t *testing.T) {
	a, st := toolApp(t)
	if a.c.Live == nil {
		a.c.Live = &curate.Live{}
	}
	st.Lock()
	st.S.Entries["e-race-1"] = &entry.Entry{
		ID: "e-race-1", Facet: entry.Interaction, Grain: entry.Action,
		Type: "rule", Text: "Synthetic concurrent read rule", Status: entry.Stable,
		First: "2026-12-01", Last: "2026-12-01", Count: 2,
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	a.c.Publish()
	st.Unlock()

	// Verify read RPCs continue succeeding while drained.
	if res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 1000}); err != nil || !res.Drained {
		t.Fatalf("initial drain = %+v, %v", res, err)
	}
	if _, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":10}`)); err != nil {
		t.Fatalf("memory.entries during drain failed: %v", err)
	}
	if _, err := a.memory(context.Background(), "tension_brief", json.RawMessage(`{"contribution":"memory","domain":"work","current_fork":"synthetic drain read check"}`)); err != nil {
		t.Fatalf("memory.tension_brief during drain failed: %v", err)
	}
	_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for ctx.Err() == nil {
				switch worker % 4 {
				case 0:
					_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 10})
					_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
				case 1:
					_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
					_, _ = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
				case 2:
					_, _ = a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":5}`))
					_, _ = a.memory(context.Background(), "tension_brief", json.RawMessage(`{"contribution":"memory","domain":"work","current_fork":"synthetic drain read check"}`))
				case 3:
					_, _ = a.event(context.Background(), "kb.forgotten", json.RawMessage(`{"source":"chats/synth-forget"}`))
					_, _ = a.event(context.Background(), "kb.changed", json.RawMessage(`{"kind":"chats","id":"synth-chat","what":"messages"}`))
				}
			}
		}(i)
	}
	time.Sleep(150 * time.Millisecond)
	a.Close()
	cancel()
	wg.Wait()
}

// TestDrainDetailSanitization asserts that DrainResult.Detail contains only fixed structured
// ASCII tokens and numeric counts across every state, with zero leakage of names, chats, paths, or hosts.
func TestDrainDetailSanitization(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	secretChat := "ConfidentialChatTitle"
	secretPerson := "SyntheticSecretPerson"
	secretPath := "/private/home/state.json"
	secretHost := "internal-host-99"

	// Put synthetic sensitive strings into running metadata and drain reason to confirm they never leak.
	a.mu.Lock()
	a.running = "daily " + secretChat
	a.mu.Unlock()
	a.drain.activeRunKind.Store(int32(drainRunDaily))
	a.drain.activeRun.Store(1)
	a.drain.activeHist.Store(1)
	releaseSave := st.BeginInFlightSave()
	releaseWrite := a.beginWrite()

	allowedPattern := regexp.MustCompile(`^[a-z0-9_=, ]+$`)
	checkDetail := func(label string, detail string) {
		t.Helper()
		if !allowedPattern.MatchString(detail) {
			t.Fatalf("%s: detail %q does not match strict sanitized pattern", label, detail)
		}
		for _, forbidden := range []string{secretChat, secretPerson, secretPath, secretHost, "/"} {
			if strings.Contains(detail, forbidden) {
				t.Fatalf("%s: detail %q leaked forbidden token %q", label, detail, forbidden)
			}
		}
	}

	sActive, _ := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
	checkDetail("active_busy", sActive.Detail)
	if !strings.Contains(sActive.Detail, "active=daily,hist") || !strings.Contains(sActive.Detail, "saves=1") || !strings.Contains(sActive.Detail, "writes=1") {
		t.Fatalf("unexpected busy detail: %q", sActive.Detail)
	}

	dMid, _ := a.handleDrain(context.Background(), wire.DrainParams{
		Action:    wire.DrainActionDrain,
		TimeoutMS: 20,
		Reason:    secretHost + ":" + secretPath + ":" + secretPerson,
	})
	checkDetail("draining_mid", dMid.Detail)

	a.drain.activeRun.Store(0)
	a.drain.activeRunKind.Store(int32(drainRunNone))
	a.drain.activeHist.Store(0)
	releaseSave()
	releaseWrite()

	dDone, _ := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain, TimeoutMS: 1000})
	checkDetail("drained", dDone.Detail)

	rRes, _ := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	checkDetail("resumed", rRes.Detail)

	a.Close()
	sClosed, _ := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
	checkDetail("closing", sClosed.Detail)
}

// TestDrainResumeConcurrentTransitionSerialization verifies that concurrent drain and
// resume calls serialize cleanly through drain.transMu and subsystem lock re-checks so an older
// drain call can never leave deltaDrainPaused=true or cancel newly resumed workers after resume.
func TestDrainResumeConcurrentTransitionSerialization(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	a.rbJobsInterval = 20 * time.Millisecond
	parentCtx, parentCancel := context.WithCancel(context.Background())
	defer parentCancel()
	a.startRulebookJobWorker(parentCtx)

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = a.handleDrain(context.Background(), wire.DrainParams{
					Action:    wire.DrainActionDrain,
					TimeoutMS: 5,
					Reason:    "cutover",
				})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = a.handleDrain(context.Background(), wire.DrainParams{
					Action: wire.DrainActionResume,
				})
			}
		}()
	}
	wg.Wait()

	// Final resume must leave every subsystem cleanly unpaused and running.
	res, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
	if err != nil || !res.Resumed {
		t.Fatalf("final resume = %+v, %v", res, err)
	}
	if a.isDraining() {
		t.Fatal("app still draining after final resume")
	}
	a.mu.Lock()
	legacyDraining := a.draining
	a.mu.Unlock()
	if legacyDraining {
		t.Fatal("legacy a.draining still true after final resume")
	}

	// Defense-in-depth: invoking subsystem pause/cancel helpers while active must be strict no-ops.
	a.pauseLiveDeltaForDrain()
	a.cancelRulebookJobsForDrain()
	a.pausePublishForDrain()
	a.pauseForgetForDrain()
	a.pauseIdleReclaimForDrain()
	a.pauseWirePlacesForDrain()
	a.cancelRun()
	a.cancelFast()
	a.cancelTick()
	a.cancelHistory()
	a.cancelStateSplitMigration()
	a.cancelBoot()

	a.deltaDrainMu.Lock()
	deltaPaused := a.deltaDrainPaused
	a.deltaDrainMu.Unlock()
	if deltaPaused {
		t.Fatal("deltaDrainPaused became true while extension is active")
	}
	a.rbJobsMu.Lock()
	rbCancelNil := a.rbJobsCancel == nil
	a.rbJobsMu.Unlock()
	if rbCancelNil {
		t.Fatal("rbJobsCancel cleared while extension is active")
	}

	// Verify LiveDelta drains cleanly after concurrent churn.
	entryID := "e-ld-serialize"
	st.Lock()
	st.S.Entries[entryID] = &entry.Entry{
		ID: entryID, Facet: entry.Interaction, Grain: entry.Action,
		Type: "rule", Text: "Synthetic serialize rule", Status: entry.Stable,
		First: "2026-12-01", Last: "2026-12-01", Count: 2,
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	a.c.Publish()
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:      store.LiveDeltaMarkWrong,
		At:        "2026-12-02T00:00:00Z",
		Day:       "2026-12-02",
		TargetIDs: []string{entryID},
		MarkedBy:  "user",
		Reason:    "synthetic serialize check",
	}); err != nil {
		t.Fatal(err)
	}
	a.scheduleLiveDeltaDrain()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if rem, _ := st.LiveDelta().PendingUpTo(); len(rem) == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("LiveDelta did not drain after concurrent drain/resume + final resume")
}

// TestDrainWorkerGenerationPreventsStaleCancelClobber verifies that exiting old workers
// (rulebookJobs and start/startTrial) cannot clobber a newer generation's cancel handle or
// activeRunKind after a rapid drain -> resume cycle.
func TestDrainWorkerGenerationPreventsStaleCancelClobber(t *testing.T) {
	t.Run("rulebook_jobs", func(t *testing.T) {
		a, _ := toolApp(t)
		defer a.Close()

		// Seed one eligible pending job file so processRulebookJobsOnce reaches rbJobsExecMu.Lock().
		pendingDir := filepath.Join(a.rulebookJobsRoot(), rulebookJobsPending)
		if err := os.MkdirAll(pendingDir, 0o700); err != nil {
			t.Fatalf("mkdir pendingDir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(pendingDir, "job-001.json"), []byte(`{"op":"noop"}`), 0o600); err != nil {
			t.Fatalf("write pending job: %v", err)
		}

		a.rbJobsInterval = 10 * time.Millisecond
		parentCtx, parentCancel := context.WithCancel(context.Background())
		defer parentCancel()

		// Hold rbJobsExecMu so gen 1 blocks inside processRulebookJobsOnce when drain cancels it.
		a.rbJobsExecMu.Lock()
		a.startRulebookJobWorker(parentCtx)

		// Give gen 1 enough time to pass initDelay (10ms), read pendingDir, and block on rbJobsExecMu.
		time.Sleep(80 * time.Millisecond)

		// Drain clears rbJobsCancel and cancels gen 1's wctx, but gen 1 is still blocked on rbJobsExecMu.
		dr, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 20,
			Reason:    "cutover",
		})
		if err != nil {
			a.rbJobsExecMu.Unlock()
			t.Fatalf("drain1: %v", err)
		}
		if dr.SafeToCutover {
			a.rbJobsExecMu.Unlock()
			t.Fatalf("expected SafeToCutover=false while gen 1 blocked, got %+v", dr)
		}

		// Resume spawns gen 2 while gen 1 has NOT yet executed its exit defer.
		if _, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
			a.rbJobsExecMu.Unlock()
			t.Fatalf("resume: %v", err)
		}
		a.rbJobsMu.Lock()
		gen2 := a.rbJobsGen
		hasCancel2 := a.rbJobsCancel != nil
		a.rbJobsMu.Unlock()
		if gen2 < 2 || !hasCancel2 {
			a.rbJobsExecMu.Unlock()
			t.Fatalf("expected gen2 >= 2 with non-nil cancel, got gen=%d hasCancel=%v", gen2, hasCancel2)
		}

		// Unblock gen 1 so its exit defer runs after gen 2 is registered.
		a.rbJobsExecMu.Unlock()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if a.drain.activeRBJobs.Load() == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := a.drain.activeRBJobs.Load(); got != 1 {
			t.Fatalf("activeRBJobs after gen 1 exit = %d, want 1 (gen 2 alive)", got)
		}

		// Gen 2's cancel handle must still be intact; a second drain must cancel gen 2 and converge.
		a.rbJobsMu.Lock()
		stillHasCancel2 := a.rbJobsCancel != nil
		a.rbJobsMu.Unlock()
		if !stillHasCancel2 {
			t.Fatal("gen 1 exit defer clobbered gen 2 rbJobsCancel")
		}
		dr2, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 2000,
			Reason:    "cutover",
		})
		if err != nil || !dr2.Drained || !dr2.SafeToCutover {
			t.Fatalf("drain2 = %+v, %v; want drained+safe", dr2, err)
		}
	})

	t.Run("start_run_generation", func(t *testing.T) {
		a, st := toolApp(t)
		defer a.Close()

		pA := "person:synth-gen"
		st.Lock()
		st.S.Contacts[pA] = &entry.Contact{
			Person: pA,
			Name:   "Contact Gen",
			Ties:   map[string]int{people.TieDM: 3},
			Score:  9,
			First:  "2026-11-01",
			Last:   "2026-11-05",
		}
		st.S.Entries["act-gen-1"] = &entry.Entry{
			ID:     "act-gen-1",
			Facet:  entry.People,
			Grain:  entry.Action,
			Person: pA,
			Part:   entry.PartFact,
			Type:   "role",
			Text:   "Synthetic generation test lead",
			Status: entry.Stable,
			First:  "2026-11-02",
			Last:   "2026-11-02",
			Count:  1,
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		a.c.Publish()

		bm := &blockingDrainModel{entered: make(chan struct{}), step: "cards"}
		a.c.Model = bm
		a.c.Cards = curate.PeopleCards{}
		a.c.Live = &curate.Live{}

		// Start gen 1 (daily, completes rapidly) and immediately start gen 2 (weekly, blocks in cards)
		// as soon as finishRun clears a.running, racing gen 1's exit defer against gen 2's registration.
		if !a.start(context.Background(), "daily", "2026-11-08") {
			t.Fatal("failed to start gen 1 pass")
		}
		deadline := time.Now().Add(3 * time.Second)
		started2 := false
		for time.Now().Before(deadline) {
			if a.start(context.Background(), "weekly", "2026-W45") {
				started2 = true
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		if !started2 {
			t.Fatal("failed to start gen 2 pass")
		}
		select {
		case <-bm.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("gen 2 pass did not reach cards model call")
		}

		// Ensure gen 1 has fully exited; gen 2's runCancel and activeRunKind must remain intact.
		time.Sleep(30 * time.Millisecond)
		a.mu.Lock()
		hasRunCancel := a.runCancel != nil
		curGen := a.runGen
		a.mu.Unlock()
		if !hasRunCancel || curGen < 2 {
			t.Fatalf("gen 1 exit defer clobbered gen 2 state: hasRunCancel=%v runGen=%d", hasRunCancel, curGen)
		}
		if got := drainRunKind(a.drain.activeRunKind.Load()); got != drainRunWeekly {
			t.Fatalf("activeRunKind = %v, want drainRunWeekly", got)
		}

		dr, err := a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 2000,
			Reason:    "cutover",
		})
		if err != nil || !dr.Drained || !dr.SafeToCutover {
			t.Fatalf("drain after gen 2 = %+v, %v; want drained+safe", dr, err)
		}
	})
}

// TestDrainLiveDeltaWorkerRecoversFromClosedPauseChAfterResume verifies that when drain
// closes deltaPauseCh and resume immediately clears deltaDrainPaused while the worker is still
// active (deltaDrainActive=true), the worker refreshes pauseCh or hands off cleanly so pending
// live-delta events are never stranded.
func TestDrainLiveDeltaWorkerRecoversFromClosedPauseChAfterResume(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	entryID := "e-ld-pause-recover"
	st.Lock()
	st.S.Entries[entryID] = &entry.Entry{
		ID: entryID, Facet: entry.Interaction, Grain: entry.Action,
		Type: "rule", Text: "Synthetic pause-recover live-delta rule", Status: entry.Stable,
		First: "2026-12-01", Last: "2026-12-01", Count: 2,
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	a.c.Publish()

	// Keep store locked while scheduling the worker so it spins in the select loop with deltaDrainActive=true.
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:      store.LiveDeltaMarkWrong,
		At:        "2026-12-02T00:00:00Z",
		Day:       "2026-12-02",
		TargetIDs: []string{entryID},
		MarkedBy:  "user",
		Reason:    "synthetic pause-recover test",
	}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	a.scheduleLiveDeltaDrain()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && a.drain.activeDelta.Load() == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	if a.drain.activeDelta.Load() == 0 {
		st.Unlock()
		t.Fatal("LiveDelta worker did not start")
	}

	// Repeat fast drain->resume pulses while the primary lock is held to exercise the
	// closed-pauseCh + deltaDrainActive=true interleaving deterministically.
	for i := 0; i < 8; i++ {
		_, _ = a.handleDrain(context.Background(), wire.DrainParams{
			Action:    wire.DrainActionDrain,
			TimeoutMS: 0,
			Reason:    "cutover",
		})
		_, _ = a.handleDrain(context.Background(), wire.DrainParams{
			Action: wire.DrainActionResume,
		})
	}
	st.Unlock()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rem, _ := st.LiveDelta().PendingUpTo()
		if len(rem) == 0 && a.drain.activeDelta.Load() == 0 {
			st.Lock()
			got := st.S.Entries[entryID]
			st.Unlock()
			if got == nil || len(got.Verdicts) == 0 || got.Verdicts[len(got.Verdicts)-1].Mark != "wrong" {
				t.Fatalf("entry after resume drain = %+v, want latest verdict mark=wrong", got)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("LiveDelta worker wedged after rapid drain->resume; pending event never drained")
}

type drainBlockingProfileProber struct {
	kbsrc.Source
	entered     chan struct{}
	canceled    chan struct{}
	allowReturn chan struct{}
	enteredOnce sync.Once
	cancelOnce  sync.Once
}

func (p *drainBlockingProfileProber) UpdateProfile(context.Context, string, *kbsrc.PersonProfile) (json.RawMessage, []kbsrc.IgnoredField, error) {
	return nil, nil, nil
}

func (p *drainBlockingProfileProber) ReadProfile(context.Context, string) (*kbsrc.PersonProfile, error) {
	return nil, nil
}

func (p *drainBlockingProfileProber) ProbeProfile(ctx context.Context, _ string) (bool, error) {
	p.enteredOnce.Do(func() { close(p.entered) })
	<-ctx.Done()
	p.cancelOnce.Do(func() { close(p.canceled) })
	<-p.allowReturn
	// Return ok=true deliberately so releaseProfiles would write to disk if it failed
	// to re-check isDraining() / ctx.Err() after the Hub RPC returned.
	return true, nil
}

// TestDrainInFlightTickBlocksCutoverAndCancelsRPC verifies that an in-flight tick()
// blocked inside a Hub RPC keeps SafeToCutover=false (with active=tick), has its context
// canceled by drain, never writes to the store after drain starts, and converges cleanly.
func TestDrainInFlightTickBlocksCutoverAndCancelsRPC(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	// Disable fast cadence and schedule windows so tick() focuses strictly on releaseProfiles.
	cfg := a.cfg()
	cfg.FastMinutes = 0
	cfg.DailyAt = "23:59"
	cfg.WeeklyAt = "23:59"
	a.c.Cfg = cfg

	chRaw, err := json.Marshal(curate.Change{
		Update: &wire.KBUpdateParams{Kind: "people", ID: "p-synth-tick"},
		Profile: &kbsrc.PersonProfile{
			Facts: []kbsrc.ProfileItem{{Text: "synthetic role", Sources: []string{"user"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Proposals = append(st.S.Proposals, &store.Proposal{
		ID:      "K-0001",
		Kind:    "person_card",
		Risk:    "low",
		Title:   "Synthetic blocked person card",
		Target:  "people/p-synth-tick",
		Change:  chRaw,
		Key:     "k-synth-tick",
		Status:  "blocked",
		Created: "2026-11-08",
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	savesBefore := st.StateSaveCount()

	prober := &drainBlockingProfileProber{
		Source:      a.c.Src,
		entered:     make(chan struct{}),
		canceled:    make(chan struct{}),
		allowReturn: make(chan struct{}),
	}
	a.c.Src = prober

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		a.tick(context.Background())
	}()

	select {
	case <-prober.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("tick() did not enter ProbeProfile RPC")
	}

	// Drain must cancel tickCtx while keeping SafeToCutover=false until tick() exits.
	dr, err := a.handleDrain(context.Background(), wire.DrainParams{
		Action:    wire.DrainActionDrain,
		TimeoutMS: 60,
		Reason:    "cutover",
	})
	if err != nil {
		close(prober.allowReturn)
		t.Fatalf("handleDrain: %v", err)
	}
	if dr.SafeToCutover {
		close(prober.allowReturn)
		t.Fatalf("SafeToCutover = true while tick() still in flight: %+v", dr)
	}
	if !strings.Contains(dr.Detail, "tick") {
		close(prober.allowReturn)
		t.Fatalf("drain detail = %q, want active tick token", dr.Detail)
	}
	select {
	case <-prober.canceled:
	case <-time.After(2 * time.Second):
		close(prober.allowReturn)
		t.Fatal("beginDrain did not cancel in-flight tick() context")
	}

	// Allow RPC to return; tick() must unwind without saving state.
	close(prober.allowReturn)
	select {
	case <-tickDone:
	case <-time.After(3 * time.Second):
		t.Fatal("tick() did not exit after RPC unblocked")
	}

	deadline := time.Now().Add(3 * time.Second)
	var final wire.DrainResult
	for time.Now().Before(deadline) {
		final, err = a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("status poll: %v", err)
		}
		if final.Drained && final.SafeToCutover {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !final.Drained || !final.SafeToCutover {
		t.Fatalf("final status after tick exit = %+v, want drained+safe", final)
	}
	if got := st.StateSaveCount(); got != savesBefore {
		t.Fatalf("StateSaveCount changed during/after drain: got %d, want %d (zero late writes)", got, savesBefore)
	}
}

// TestDrainTimeoutOverflowClampAndResumePendingFlushes verifies:
//   - huge TimeoutMS (math.MaxInt) is clamped safely in integer ms without overflowing to a negative duration;
//   - pendingShown queued during drain is flushed promptly after action="resume".
func TestDrainTimeoutOverflowClampAndResumePendingFlushes(t *testing.T) {
	a, st := toolApp(t)
	defer a.Close()

	// Hold activeBoot=1 for 40ms and pass TimeoutMS=math.MaxInt; without integer clamping,
	// time.Duration(math.MaxInt)*time.Millisecond overflows negative and returns immediately not-drained.
	a.drain.activeBoot.Add(1)
	go func() {
		time.Sleep(40 * time.Millisecond)
		a.drain.activeBoot.Add(-1)
	}()
	start := time.Now()
	dr, err := a.handleDrain(context.Background(), wire.DrainParams{
		Action:    wire.DrainActionDrain,
		TimeoutMS: math.MaxInt,
		Reason:    "cutover",
	})
	elapsed := time.Since(start)
	if err != nil || !dr.Drained || !dr.SafeToCutover {
		t.Fatalf("drain(TimeoutMS=math.MaxInt) = %+v, %v (elapsed=%s); want drained+safe", dr, err, elapsed)
	}
	if elapsed < 30*time.Millisecond {
		t.Fatalf("drain(TimeoutMS=math.MaxInt) returned in %s (<30ms), indicating timer overflow", elapsed)
	}

	// Queue a pendingShown proposal ID while drained, then resume and verify it flushes cleanly.
	st.Lock()
	st.S.Proposals = append(st.S.Proposals, &store.Proposal{
		ID:      "K-0099",
		Kind:    "pin_fact",
		Risk:    "low",
		Title:   "Synthetic pending shown proposal",
		Status:  "pending",
		Created: "2026-11-08",
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	a.mu.Lock()
	a.pendingShown = map[string]struct{}{"K-0099": {}}
	a.mu.Unlock()

	if _, err := a.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
		t.Fatalf("resume: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st.Lock()
		shown := ""
		for _, p := range st.S.Proposals {
			if p.ID == "K-0099" {
				shown = p.Shown
				break
			}
		}
		st.Unlock()
		if shown != "" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("pendingShown was not flushed after drain resume")
}

var _ io.Closer = (*store.Store)(nil)
