package softfail_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/softfail"
)

func toolUseItem(id, name, rawJSON string) proto.Item {
	return proto.Item{
		Kind:      proto.KindToolUse,
		ToolUseID: id,
		ToolName:  name,
		ToolInput: json.RawMessage(rawJSON),
	}
}

func foldDiffItem(path string) proto.Item {
	return proto.Item{
		Kind: proto.KindFold,
		Fold: &proto.Fold{
			Items:   2,
			Tools:   1,
			Changes: []proto.FoldChange{{Path: path, Add: 3, Del: 1, Exact: true}},
		},
	}
}

func foldEmptyItem(tools ...string) proto.Item {
	return proto.Item{
		Kind: proto.KindFold,
		Fold: &proto.Fold{
			Items:     2,
			Tools:     len(tools),
			ToolNames: tools,
			Changes:   []proto.FoldChange{},
		},
	}
}

func TestCanonicalToolHashKeyOrderAndFallbacks(t *testing.T) {
	h1 := softfail.CanonicalToolHash("Read", []byte(`{"path":"a.go","meta":{"z":1,"a":[true,{"d":4,"c":3}]}}`))
	h2 := softfail.CanonicalToolHash("Read", []byte(`{ "meta": { "a": [true, {"c": 3, "d": 4}], "z": 1 }, "path": "a.go" }`))
	if h1 != h2 {
		t.Fatalf("canonical hashes diverged: %s != %s", h1, h2)
	}
	hDiffTool := softfail.CanonicalToolHash("Grep", []byte(`{"path":"a.go","meta":{"z":1,"a":[true,{"d":4,"c":3}]}}`))
	if h1 == hDiffTool {
		t.Fatal("different tool names must not produce identical hash")
	}
	hRaw1 := softfail.CanonicalToolHash("Bash", []byte("  not-json {broken  "))
	hRaw2 := softfail.CanonicalToolHash("Bash", []byte("not-json {broken"))
	if hRaw1 != hRaw2 || hRaw1 == "" {
		t.Fatalf("invalid JSON fallback should hash deterministically: %q vs %q", hRaw1, hRaw2)
	}
}

func TestToolLoopConsecutiveWindowAndDiffReset(t *testing.T) {
	now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	tr := softfail.New(
		softfail.WithMode(softfail.ModeObserve),
		softfail.WithClock(func() time.Time { return now }),
		softfail.WithLogger(logger),
	)

	// 3 identical calls with reordered keys -> not yet triggered.
	res := tr.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, []proto.Item{
		toolUseItem("1", "Read", `{"b":2,"a":1}`),
		toolUseItem("2", "Read", `{"a":1,"b":2}`),
		toolUseItem("3", "Read", `{ "b": 2, "a": 1 }`),
	}, "", "", ""))
	if res.Triggered() {
		t.Fatalf("3 consecutive calls should not trigger: %+v", res)
	}

	// 4th consecutive call across next turn triggers SignalToolLoop in observe mode.
	res = tr.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, []proto.Item{
		toolUseItem("4", "Read", `{"a":1,"b":2}`),
	}, "", "", ""))
	if !res.Triggered() || res.Signal() != softfail.SignalToolLoop {
		t.Fatalf("4th consecutive call got signal=%q triggered=%v", res.Signal(), res.Triggered())
	}
	if res.SuppressAutoLoop() || res.EmitNotice() || tr.IsSuppressed("m1", "s1") {
		t.Fatal("observe mode must never suppress auto-loops or emit feed notices")
	}
	if !strings.Contains(logBuf.String(), "tool_loop") {
		t.Fatalf("expected structured slog warning, got %q", logBuf.String())
	}
	snaps := tr.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != softfail.BreakerName || snaps[0].State() != breakerreg.StateDegraded {
		t.Fatalf("observe breaker snapshots = %+v, want StateDegraded", snaps)
	}

	// Intervening file-diff progress resets loop state and clears active breaker.
	res = tr.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, []proto.Item{
		foldDiffItem("server/a.go"),
		toolUseItem("5", "Read", `{"a":1,"b":2}`),
		toolUseItem("6", "Read", `{"a":1,"b":2}`),
	}, "", "", ""))
	if res.Triggered() {
		t.Fatalf("diff progress should reset prior streak: %+v", res)
	}
	if snaps := tr.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("after diff recovery breaker=%+v, want StateClosed", snaps)
	}

	// Sliding window: 5 identical calls interleaved with other calls within 16 triggers SignalToolLoop.
	trWin := softfail.New(softfail.WithMode(softfail.ModeObserve), softfail.WithClock(func() time.Time { return now }))
	var items []proto.Item
	for i := range 4 {
		items = append(items,
			toolUseItem(fmt.Sprintf("r%d", i), "Grep", `{"q":"needle","dir":"."}`),
			toolUseItem(fmt.Sprintf("o%d", i), "Read", fmt.Sprintf(`{"path":"f%d.go"}`, i)),
		)
	}
	if r := trWin.Observe(softfail.NewTurnObservation("m1", "s2", softfail.RoleWorker, false, items, "", "", "")); r.Triggered() {
		t.Fatalf("4 in window of 8 should not trigger: %+v", r)
	}
	r := trWin.Observe(softfail.NewTurnObservation("m1", "s2", softfail.RoleWorker, false, []proto.Item{
		toolUseItem("r5", "Grep", `{"dir":".","q":"needle"}`),
	}, "", "", ""))
	if !r.Triggered() || r.Signal() != softfail.SignalToolLoop {
		t.Fatalf("5 in window of 9 should trigger SignalToolLoop, got %+v", r)
	}

	// Intervening diff mid-turn prevents 2 before + 2 after from combining into 4.
	trMid := softfail.New(softfail.WithMode(softfail.ModeObserve))
	rMid := trMid.Observe(softfail.NewTurnObservation("m1", "s3", softfail.RoleWorker, false, []proto.Item{
		toolUseItem("a", "Read", `{"path":"x.go"}`),
		toolUseItem("b", "Read", `{"path":"x.go"}`),
		{Kind: proto.KindToolResult, ToolUseID: "e1", Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK, Patch: "@@ -1 +1 @@"}},
		toolUseItem("c", "Read", `{"path":"x.go"}`),
		toolUseItem("d", "Read", `{"path":"x.go"}`),
	}, "", "", ""))
	if rMid.Triggered() {
		t.Fatalf("intervening outcome diff should reset loop counter: %+v", rMid)
	}
}

func TestZeroProgressAndStrictExemptions(t *testing.T) {
	now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	tr := softfail.New(softfail.WithMode(softfail.ModeObserve), softfail.WithClock(func() time.Time { return now }))

	// Main, Leader, and plan/read-only modes are STRICTLY exempt even across 6 zero-diff turns.
	exemptCases := []struct {
		name     string
		session  string
		role     softfail.SessionRole
		readOnly bool
	}{
		{"main", "s-main", softfail.RoleMain, false},
		{"leader", "s-leader", softfail.RoleLeader, false},
		{"plan_readonly", "s-plan", softfail.RoleWorker, true},
	}
	for _, tc := range exemptCases {
		for turn := range 6 {
			res := tr.Observe(softfail.NewTurnObservation("m1", tc.session, tc.role, tc.readOnly, []proto.Item{
				foldEmptyItem("Read", "Grep"),
			}, "", "", ""))
			if res.Triggered() {
				t.Fatalf("%s turn %d must be exempt from SignalZeroProgress, got %+v", tc.name, turn+1, res)
			}
		}
	}

	// Writable worker: 3 turns with empty Fold.Changes -> not yet triggered; 4th triggers SignalZeroProgress.
	for turn := 1; turn <= 3; turn++ {
		res := tr.Observe(softfail.NewTurnObservation("m1", "s-worker", softfail.RoleWorker, false, []proto.Item{
			foldEmptyItem("Read"),
		}, "", "", ""))
		if res.Triggered() {
			t.Fatalf("turn %d should not trigger zero progress yet: %+v", turn, res)
		}
	}
	res := tr.Observe(softfail.NewTurnObservation("m1", "s-worker", softfail.RoleWorker, false, []proto.Item{
		foldEmptyItem("Read"),
	}, "", "", ""))
	if !res.Triggered() || res.Signal() != softfail.SignalZeroProgress || res.Streak() != 4 {
		t.Fatalf("4th empty worker turn got %+v, want SignalZeroProgress streak=4", res)
	}

	// Failed Edit tool call does NOT count as mutating progress; successful Edit resets streak cleanly.
	trEdit := softfail.New(softfail.WithMode(softfail.ModeObserve))
	for i := range 4 {
		r := trEdit.Observe(softfail.NewTurnObservation("m1", "s-err-edit", softfail.RoleWorker, false, []proto.Item{
			toolUseItem(fmt.Sprintf("e%d", i), "Edit", fmt.Sprintf(`{"path":"a%d.go"}`, i)),
			{Kind: proto.KindToolResult, ToolUseID: fmt.Sprintf("e%d", i), IsError: true},
		}, "", "", ""))
		if i == 3 && (!r.Triggered() || r.Signal() != softfail.SignalZeroProgress) {
			t.Fatalf("4 failed Edit turns should trigger SignalZeroProgress, got %+v", r)
		}
	}
	rClean := trEdit.Observe(softfail.NewTurnObservation("m1", "s-err-edit", softfail.RoleWorker, false, []proto.Item{
		toolUseItem("ok1", "Edit", `{"path":"real.go"}`),
		{Kind: proto.KindToolResult, ToolUseID: "ok1", IsError: false},
	}, "", "", ""))
	if rClean.Triggered() {
		t.Fatalf("successful mutating Edit should recover from zero progress: %+v", rClean)
	}
}

func TestProtocolErrorStreakAndReset(t *testing.T) {
	tr := softfail.New(softfail.WithMode(softfail.ModeObserve))

	// Non-protocol errors (usage_limit / stopped) never advance protocol error streak.
	for range 4 {
		if r := tr.Observe(softfail.NewTurnObservation("m1", "s-lim", softfail.RoleWorker, false, nil, "", proto.TurnErrorUsageLimit, "invalid json limit")); r.Triggered() {
			t.Fatalf("usage_limit should not count as protocol error: %+v", r)
		}
	}

	// 2 protocol errors -> clean turn resets -> 2 more protocol errors -> NOT triggered.
	for range 2 {
		tr.Observe(softfail.NewTurnObservation("m1", "s-proto", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "expected pending tool step"))
	}
	tr.Observe(softfail.NewTurnObservation("m1", "s-proto", softfail.RoleWorker, false, []proto.Item{foldDiffItem("x.go")}, "", "", ""))
	for range 2 {
		if r := tr.Observe(softfail.NewTurnObservation("m1", "s-proto", softfail.RoleWorker, false, nil, "", proto.TurnErrorTransient, "malformed json in stream")); r.Triggered() {
			t.Fatalf("streak should have reset after clean turn: %+v", r)
		}
	}
	// 3rd consecutive protocol error triggers SignalProtocolError.
	r3 := tr.Observe(softfail.NewTurnObservation("m1", "s-proto", softfail.RoleWorker, false, nil, proto.TurnErrorUpstreamInvalidArgument, proto.TurnErrorTransient, "invalid argument"))
	if !r3.Triggered() || r3.Signal() != softfail.SignalProtocolError || r3.Streak() != 3 {
		t.Fatalf("3rd consecutive protocol error got %+v, want SignalProtocolError streak=3", r3)
	}
}

func TestModesOffObserveEnforceAndDeduplicatedNotice(t *testing.T) {
	if got := softfail.ParseMode(""); got != softfail.ModeObserve {
		t.Fatalf("empty mode = %v, want observe", got)
	}
	if got := softfail.ParseMode("bogus"); got != softfail.ModeObserve {
		t.Fatalf("invalid mode = %v, want observe", got)
	}
	if got := softfail.ParseMode("OFF"); got != softfail.ModeOff {
		t.Fatalf("OFF mode = %v, want off", got)
	}
	if got := softfail.ParseMode("Enforce"); got != softfail.ModeEnforce {
		t.Fatalf("Enforce mode = %v, want enforce", got)
	}

	now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)

	// Off mode: complete no-op and StateClosed.
	trOff := softfail.New(softfail.WithMode(softfail.ModeOff), softfail.WithClock(func() time.Time { return now }))
	for range 5 {
		r := trOff.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
		if r.Triggered() || r.SuppressAutoLoop() || r.EmitNotice() {
			t.Fatalf("off mode must be a no-op: %+v", r)
		}
	}
	if snaps := trOff.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("off mode breaker = %+v, want StateClosed", snaps)
	}

	// Enforce mode: suppresses auto-loops, emits at most one deduplicated notice per episode, StatePaused in breakerreg.
	trEnf := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
	for range 2 {
		trEnf.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
	}
	r3 := trEnf.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
	if !r3.Triggered() || !r3.SuppressAutoLoop() || !r3.EmitNotice() || !trEnf.IsSuppressed("m1", "s1") {
		t.Fatalf("enforce 3rd error got %+v", r3)
	}
	feedID1 := r3.NoticeFeedID("todo-1")
	if !strings.Contains(feedID1, "softfail:todo-1:s1:protocol_error:1") {
		t.Fatalf("unexpected feed ID: %q", feedID1)
	}
	snaps := trEnf.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StatePaused {
		t.Fatalf("enforce breaker = %+v, want StatePaused", snaps)
	}

	// 4th consecutive error in same episode keeps suppressing, does NOT emit a second notice.
	r4 := trEnf.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
	if !r4.SuppressAutoLoop() || r4.EmitNotice() {
		t.Fatalf("same episode should suppress without second notice: %+v", r4)
	}

	// Reset clears suppression and breaker state cleanly.
	trEnf.Reset("m1", "s1")
	if trEnf.IsSuppressed("m1", "s1") {
		t.Fatal("Reset must clear suppression")
	}
	if snaps := trEnf.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("post-reset breaker = %+v, want StateClosed", snaps)
	}
}

func TestBoundedEvictionAndConcurrentRaceSafety(t *testing.T) {
	now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clk := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
	tr := softfail.New(
		softfail.WithMode(softfail.ModeEnforce),
		softfail.WithMaxSessions(4),
		softfail.WithClock(clk),
	)

	// Trigger active stall on s0, then insert 10 inactive sessions: active s0 must survive inactive eviction.
	for range 3 {
		tr.Observe(softfail.NewTurnObservation("m1", "s0", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
	}
	for i := 1; i <= 10; i++ {
		tr.Observe(softfail.NewTurnObservation("m1", fmt.Sprintf("s%d", i), softfail.RoleWorker, false, []proto.Item{foldEmptyItem("Read")}, "", "", ""))
	}
	if got := tr.SessionCount(); got > 4 {
		t.Fatalf("SessionCount = %d, want <= 4", got)
	}
	if !tr.IsSuppressed("m1", "s0") {
		t.Fatal("active stalled session should be preserved when inactive entries can be evicted")
	}

	// Concurrent stress test under -race (no time.Sleep).
	trRace := softfail.New(
		softfail.WithMode(softfail.ModeEnforce),
		softfail.WithMaxSessions(16),
		softfail.WithLogger(slog.New(slog.DiscardHandler)),
	)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sess := fmt.Sprintf("sess-%d", id%24)
			for step := range 40 {
				trRace.Observe(softfail.NewTurnObservation("m1", sess, softfail.RoleWorker, false, []proto.Item{
					toolUseItem("t", "Read", fmt.Sprintf(`{"k":%d}`, step%3)),
				}, "", "", ""))
				_ = trRace.IsSuppressed("m1", sess)
				_ = trRace.BreakerSnapshots(time.Now())
				if step%13 == 0 {
					trRace.Reset("m1", sess)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := trRace.SessionCount(); got > 16 {
		t.Fatalf("concurrent SessionCount = %d, want <= 16", got)
	}
}

func TestReviewRegressionsP1AndP2(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

	// A P1-1: "readonly" / "read-only" permission modes are strictly exempt from SignalZeroProgress.
	t.Run("readonly_permission_modes_exempt", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeObserve), softfail.WithClock(func() time.Time { return now }))
		for _, mode := range []string{"readonly", "read-only", "READ-ONLY", proto.ModePlan} {
			for i := range 6 {
				r := tr.ObserveSession(proto.Session{
					MachineID: "m1", SessionID: "s-" + mode, PermissionMode: mode, UpdatedAt: now.Add(time.Duration(i) * time.Second),
				}, false, false, false, []proto.Item{foldEmptyItem("Read")}, false)
				if r.Triggered() {
					t.Fatalf("mode %q turn %d must be exempt from SignalZeroProgress, got %+v", mode, i+1, r)
				}
			}
		}
	})

	// A P1-2: 6-round Codex Edit(f1..f6) (empty Patch/Files, OutcomeOK) + Bash("go test ./...") must NOT trigger SignalToolLoop,
	// whereas OutcomeDenied mutating edit does NOT count as progress and identical-input Edit 4x STILL triggers SignalToolLoop.
	t.Run("codex_edit_test_iterations_and_denied_outcome", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeObserve), softfail.WithClock(func() time.Time { return now }))
		for i := range 6 {
			editID := fmt.Sprintf("ed-%d", i)
			testID := fmt.Sprintf("ts-%d", i)
			r := tr.Observe(softfail.NewTurnObservation("m1", "s-codex", softfail.RoleWorker, false, []proto.Item{
				toolUseItem(editID, "Edit", fmt.Sprintf(`{"file":"f%d.go","old":"a","new":"b"}`, i)),
				{Kind: proto.KindToolResult, ToolUseID: editID, IsError: false, Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}},
				toolUseItem(testID, "Bash", `{"command":"go test ./..."}`),
				{Kind: proto.KindToolResult, ToolUseID: testID, IsError: false, Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}},
			}, "", "", "").WithTurnAt(now.Add(time.Duration(i) * time.Second)))
			if r.Triggered() {
				t.Fatalf("normal Codex Edit->go test round %d falsely triggered %+v", i+1, r)
			}
		}

		// OutcomeDenied on mutating Edit must NOT count as progress (triggers SignalZeroProgress after 4 turns).
		for i := range 4 {
			id := fmt.Sprintf("deny-%d", i)
			r := tr.Observe(softfail.NewTurnObservation("m1", "s-denied", softfail.RoleWorker, false, []proto.Item{
				toolUseItem(id, "Edit", fmt.Sprintf(`{"file":"d%d.go"}`, i)),
				{Kind: proto.KindToolResult, ToolUseID: id, IsError: false, Outcome: &proto.ToolOutcome{Status: proto.OutcomeDenied}},
			}, "", "", "").WithTurnAt(now.Add(time.Duration(i) * time.Second)))
			if i == 3 && (!r.Triggered() || r.Signal() != softfail.SignalZeroProgress) {
				t.Fatalf("4 OutcomeDenied edits should trigger SignalZeroProgress, got %+v", r)
			}
		}

		// 4 identical-input Edit calls STILL trigger SignalToolLoop.
		var sameEdits []proto.Item
		for i := range 4 {
			id := fmt.Sprintf("same-%d", i)
			sameEdits = append(sameEdits,
				toolUseItem(id, "Edit", `{"file":"same.go","old":"x","new":"y"}`),
				proto.Item{Kind: proto.KindToolResult, ToolUseID: id, IsError: false, Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}},
			)
		}
		if r := tr.Observe(softfail.NewTurnObservation("m1", "s-same-edit", softfail.RoleWorker, false, sameEdits, "", "", "")); !r.Triggered() || r.Signal() != softfail.SignalToolLoop {
			t.Fatalf("4 identical-input Edit calls should still trigger SignalToolLoop, got %+v", r)
		}
	})

	// A P1-3: Read-only SignalToolLoop recovers on next clean non-looping turn; ReopenedAt clears enforce suppression.
	t.Run("readonly_tool_loop_recovery_and_reopen_reset", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		r1 := tr.Observe(softfail.NewTurnObservation("m1", "s-ro", softfail.RoleWorker, true, []proto.Item{
			toolUseItem("1", "Read", `{"p":"a.go"}`),
			toolUseItem("2", "Read", `{"p":"a.go"}`),
			toolUseItem("3", "Read", `{"p":"a.go"}`),
			toolUseItem("4", "Read", `{"p":"a.go"}`),
		}, "", "", "").WithTurnAt(now))
		if !r1.Triggered() || r1.Signal() != softfail.SignalToolLoop || !tr.IsSuppressed("m1", "s-ro") {
			t.Fatalf("read-only tool loop should trigger & suppress: %+v", r1)
		}
		// Next clean non-looping read-only turn clears SignalToolLoop and restores StateClosed.
		r2 := tr.Observe(softfail.NewTurnObservation("m1", "s-ro", softfail.RoleWorker, true, []proto.Item{
			toolUseItem("5", "Read", `{"p":"b.go"}`),
		}, "", "", "").WithTurnAt(now.Add(time.Second)))
		if r2.Triggered() || tr.IsSuppressed("m1", "s-ro") {
			t.Fatalf("clean non-looping read-only turn must recover, got %+v", r2)
		}
		if snaps := tr.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("post-recovery read-only breaker = %+v, want StateClosed", snaps)
		}

		// ReopenedAt clears enforce suppression and resets zero-progress streak.
		for i := range 4 {
			tr.Observe(softfail.NewTurnObservation("m1", "s-reopen", softfail.RoleWorker, false, []proto.Item{foldEmptyItem("Read")}, "", "", "").
				WithTurnAt(now.Add(time.Duration(i) * time.Second)))
		}
		if !tr.IsSuppressed("m1", "s-reopen") {
			t.Fatal("expected enforce suppression after 4 empty turns")
		}
		rReopen := tr.Observe(softfail.NewTurnObservation("m1", "s-reopen", softfail.RoleWorker, false, []proto.Item{foldEmptyItem("Read")}, "", "", "").
			WithTurnAt(now.Add(10 * time.Second)).WithReopenedAt(now.Add(9 * time.Second)))
		if rReopen.Triggered() || tr.IsSuppressed("m1", "s-reopen") {
			t.Fatalf("task reopen must clear enforce suppression, got %+v", rReopen)
		}
	})

	// A P1-4: Waiting-on-user sessions, skipZeroProgress (!read), and errClass-only turns never increment SignalZeroProgress.
	t.Run("waiting_unread_and_errclass_skip_zero_progress", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeObserve), softfail.WithClock(func() time.Time { return now }))
		for i := range 5 {
			rWait := tr.ObserveSession(proto.Session{
				MachineID: "m1", SessionID: "s-wait", State: proto.StateNeedsYou, UpdatedAt: now.Add(time.Duration(i) * time.Second),
			}, false, false, false, nil, false)
			rBlocked := tr.ObserveSession(proto.Session{
				MachineID: "m1", SessionID: "s-blocked", Status: proto.StatusBlocked, UpdatedAt: now.Add(time.Duration(i) * time.Second),
			}, false, false, false, nil, false)
			rPending := tr.ObserveSession(proto.Session{
				MachineID: "m1", SessionID: "s-pending", PendingInteractions: 1, UpdatedAt: now.Add(time.Duration(i) * time.Second),
			}, false, false, false, nil, false)
			rUnread := tr.Observe(softfail.NewTurnObservation("m1", "s-unread", softfail.RoleWorker, false, nil, "", "", "").
				WithTurnAt(now.Add(time.Duration(i) * time.Second)).WithSkipZeroProgress(true))
			rErrClass := tr.Observe(softfail.NewTurnObservation("m1", "s-errclass", softfail.RoleWorker, false, nil, "", proto.TurnErrorTransient, "").
				WithTurnAt(now.Add(time.Duration(i) * time.Second)))
			if rWait.Triggered() || rBlocked.Triggered() || rPending.Triggered() || rUnread.Triggered() || rErrClass.Triggered() {
				t.Fatalf("turn %d falsely triggered zero progress: wait=%v blocked=%v pending=%v unread=%v errClass=%v",
					i+1, rWait.Triggered(), rBlocked.Triggered(), rPending.Triggered(), rUnread.Triggered(), rErrClass.Triggered())
			}
		}
	})

	// A P1-5: Duplicate turnAt protocol error (first items=nil, second items!=nil) never double-counts.
	t.Run("protocol_error_same_turn_dedup_across_items", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		t1 := now
		t2 := now.Add(time.Second)
		t3 := now.Add(2 * time.Second)
		items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "partial"}}
		for _, turnAt := range []time.Time{t1, t2} {
			rA := tr.Observe(softfail.NewTurnObservation("m1", "s-dedup", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync").WithTurnAt(turnAt))
			rB := tr.Observe(softfail.NewTurnObservation("m1", "s-dedup", softfail.RoleWorker, false, items, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync").WithTurnAt(turnAt))
			if rA.Triggered() || rB.Triggered() {
				t.Fatalf("2 distinct protocol error turns (even observed twice each) must NOT trigger threshold 3: rA=%+v rB=%+v", rA, rB)
			}
		}
		r3 := tr.Observe(softfail.NewTurnObservation("m1", "s-dedup", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync").WithTurnAt(t3))
		if !r3.Triggered() || r3.Signal() != softfail.SignalProtocolError || r3.Streak() != 3 {
			t.Fatalf("3rd distinct protocol error turn got %+v, want SignalProtocolError streak=3", r3)
		}
	})

	// A P2-1: CanonicalToolHash caps JSON DOM normalization at 64 KiB safely.
	t.Run("canonical_hash_large_payload_capped", func(t *testing.T) {
		big := []byte(`{"k":"` + strings.Repeat("a", 70<<10) + `"}`)
		h1 := softfail.CanonicalToolHash("Write", append([]byte("  "), big...))
		h2 := softfail.CanonicalToolHash("Write", big)
		if h1 == "" || h1 != h2 {
			t.Fatalf("large payload hash mismatch: %q vs %q", h1, h2)
		}
	})

	// Follow-up B4 & B5: Localized trilingual NoticeText + restart-unique NoticeFeedID across Tracker restarts.
	t.Run("localized_notice_text_and_restart_unique_feed_id", func(t *testing.T) {
		tr1 := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		tr2 := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		var r1, r1Same, r2 softfail.Result
		for range 3 {
			r1 = tr1.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
			r2 = tr2.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
		}
		r1Same = tr1.Observe(softfail.NewTurnObservation("m1", "s1", softfail.RoleWorker, false, nil, proto.TurnErrorRuntimeStepDesync, proto.TurnErrorTransient, "desync"))
		id1 := r1.NoticeFeedID("todo-1")
		id1Same := r1Same.NoticeFeedID("todo-1")
		id2 := r2.NoticeFeedID("todo-1")
		if id1 != id1Same {
			t.Fatalf("within-episode NoticeFeedID changed: %q vs %q", id1, id1Same)
		}
		if id1 == id2 {
			t.Fatalf("distinct Tracker instances (restart) collided on NoticeFeedID %q", id1)
		}
		if !strings.HasPrefix(id1, "softfail:todo-1:s1:protocol_error:1:") {
			t.Fatalf("unexpected restart-unique NoticeFeedID format: %q", id1)
		}
		for _, tc := range []struct {
			lang i18n.Lang
			want string
		}{
			{i18n.En, "Build task paused automatic retries/rework (repeated protocol or stream errors)."},
			{i18n.ZhHans, "Build task已暂停自动重试与返工（连续出现协议或流解析错误）。"},
			{i18n.Ja, "Build taskは自動リトライ・やり直しを一時停止しました（プロトコルまたはストリームエラーの連続発生）。"},
		} {
			if got := r1.NoticeText(tc.lang, "Build task"); got != tc.want {
				t.Fatalf("NoticeText(%s) = %q, want %q", tc.lang, got, tc.want)
			}
		}
		if got := r1.NoticeText(i18n.ZhHans, "  "); !strings.Contains(got, "执行代理") {
			t.Fatalf("empty title zh-Hans default = %q", got)
		}
	})
}

func TestZeroProgressClearsOnReadOnlyOrExemptRoleTransition(t *testing.T) {
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

	t.Run("plan_mode_clears_zero_progress_suppression_and_breaker", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		for i := range 4 {
			tr.ObserveSession(proto.Session{
				MachineID: "m1", SessionID: "s-mode", UpdatedAt: now.Add(time.Duration(i) * time.Second),
			}, false, false, false, []proto.Item{foldEmptyItem("Read")}, false)
		}
		if !tr.IsSuppressed("m1", "s-mode") {
			t.Fatal("expected enforce suppression after 4 zero-progress worker turns")
		}

		// Switching the session to plan (read-only) mode makes it exempt from SignalZeroProgress
		// and must clear suppression and restore StateClosed even without diffs/edits.
		r := tr.ObserveSession(proto.Session{
			MachineID: "m1", SessionID: "s-mode", PermissionMode: proto.ModePlan, UpdatedAt: now.Add(10 * time.Second),
		}, false, false, false, []proto.Item{foldEmptyItem("Read")}, false)
		if r.Triggered() || r.SuppressAutoLoop() || tr.IsSuppressed("m1", "s-mode") {
			t.Fatalf("plan mode transition must clear SignalZeroProgress suppression, got %+v (suppressed=%v)", r, tr.IsSuppressed("m1", "s-mode"))
		}
		if snaps := tr.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("breaker after plan mode transition = %+v, want StateClosed", snaps)
		}
	})

	t.Run("exempt_role_clears_zero_progress_suppression_and_breaker", func(t *testing.T) {
		tr := softfail.New(softfail.WithMode(softfail.ModeEnforce), softfail.WithClock(func() time.Time { return now }))
		for i := range 4 {
			tr.Observe(softfail.NewTurnObservation("m1", "s-role", softfail.RoleWorker, false, []proto.Item{foldEmptyItem("Read")}, "", "", "").
				WithTurnAt(now.Add(time.Duration(i) * time.Second)))
		}
		if !tr.IsSuppressed("m1", "s-role") {
			t.Fatal("expected enforce suppression after 4 zero-progress worker turns")
		}

		r := tr.Observe(softfail.NewTurnObservation("m1", "s-role", softfail.RoleLeader, false, []proto.Item{foldEmptyItem("Read")}, "", "", "").
			WithTurnAt(now.Add(10 * time.Second)))
		if r.Triggered() || r.SuppressAutoLoop() || tr.IsSuppressed("m1", "s-role") {
			t.Fatalf("exempt role transition must clear SignalZeroProgress suppression, got %+v (suppressed=%v)", r, tr.IsSuppressed("m1", "s-role"))
		}
		if snaps := tr.BreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("breaker after exempt role transition = %+v, want StateClosed", snaps)
		}
	})
}
