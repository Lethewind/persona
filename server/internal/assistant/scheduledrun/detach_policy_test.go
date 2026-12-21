package scheduledrun

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestShouldOmitRoutineConclusionTruthTable(t *testing.T) {
	type args struct {
		detached         bool
		isFailure        bool
		isAskedOnly      bool
		isBriefing       bool
		isManual         bool
		targetsMain      bool
		ownerWaiting     bool
		summaryPersisted bool
	}
	eval := func(a args) bool {
		return ShouldOmitRoutineConclusion(
			a.detached, a.isFailure, a.isAskedOnly, a.isBriefing,
			a.isManual, a.targetsMain, a.ownerWaiting, a.summaryPersisted,
		)
	}
	base := args{
		detached:         true,
		isFailure:        false,
		isAskedOnly:      true,
		isBriefing:       false,
		isManual:         false,
		targetsMain:      false,
		ownerWaiting:     false,
		summaryPersisted: true,
	}
	if !eval(base) {
		t.Fatalf("clean detached routine = false, want true")
	}

	cases := []struct {
		name   string
		mutate func(*args)
	}{
		{"detached off", func(a *args) { a.detached = false }},
		{"failure always relays", func(a *args) { a.isFailure = true }},
		{"every-run push always relays", func(a *args) { a.isAskedOnly = false }},
		{"briefing always relays", func(a *args) { a.isBriefing = true }},
		{"manual run always relays", func(a *args) { a.isManual = true }},
		{"main-targeted run always relays", func(a *args) { a.targetsMain = true }},
		{"owner waiting always relays", func(a *args) { a.ownerWaiting = true }},
		{"summary not durably persisted always relays", func(a *args) { a.summaryPersisted = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.mutate(&in)
			if eval(in) {
				t.Fatalf("ShouldOmitRoutineConclusion(%+v) = true, want false", in)
			}
		})
	}
}

func TestAdvanceSeenMonotonicPerSessionAndRejectsFuture(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	var cur assistantwire.BackgroundSeen

	next, changed, err := AdvanceSeen(cur, assistantwire.BackgroundSeenSurfaceRoutines, "", now.Add(-5*time.Minute), now)
	if err != nil || !changed {
		t.Fatalf("first advance = (%+v, %v, %v), want changed=true", next, changed, err)
	}
	if !next.RoutinesSeenAt.Equal(now.Add(-5*time.Minute)) || !next.MainSeenAt.IsZero() {
		t.Fatalf("unexpected watermarks: %+v", next)
	}

	// Delayed receipt from older tab must not regress watermark.
	stale, changed, err := AdvanceSeen(next, assistantwire.BackgroundSeenSurfaceRoutines, "", now.Add(-20*time.Minute), now)
	if err != nil || changed || !stale.RoutinesSeenAt.Equal(next.RoutinesSeenAt) {
		t.Fatalf("stale advance = (%+v, %v, %v), want unchanged", stale, changed, err)
	}

	// Duplicate receipt must report changed=false.
	dup, changed, err := AdvanceSeen(next, assistantwire.BackgroundSeenSurfaceRoutines, "", next.RoutinesSeenAt, now)
	if err != nil || changed || !dup.RoutinesSeenAt.Equal(next.RoutinesSeenAt) {
		t.Fatalf("duplicate advance = (%+v, %v, %v), want unchanged", dup, changed, err)
	}

	// Sub-millisecond progress advances monotonically.
	tMicro1 := now.Add(-2 * time.Minute).Add(111 * time.Microsecond)
	tMicro2 := now.Add(-2 * time.Minute).Add(222 * time.Microsecond)
	s1, changed, err := AdvanceSeen(next, assistantwire.BackgroundSeenSurfaceMain, "main-a", tMicro1, now)
	if err != nil || !changed || !s1.MainSeenBySession["main-a"].Equal(tMicro1) {
		t.Fatalf("per-session main advance = (%+v, %v, %v)", s1, changed, err)
	}
	s2, changed, err := AdvanceSeen(s1, assistantwire.BackgroundSeenSurfaceMain, "main-a", tMicro2, now)
	if err != nil || !changed || !s2.MainSeenBySession["main-a"].Equal(tMicro2) {
		t.Fatalf("sub-millisecond advance = (%+v, %v, %v)", s2, changed, err)
	}
	// Switching to main-b must keep main-a independent and never mark main-b seen from main-a.
	if _, exists := s2.MainSeenBySession["main-b"]; exists {
		t.Fatalf("main-b unexpectedly marked seen: %+v", s2.MainSeenBySession)
	}
	if !s2.MainSeenAt.IsZero() {
		t.Fatalf("session-scoped main advance should not set global MainSeenAt: %+v", s2)
	}

	// Any future timestamp (near or far) is rejected so replaying a future receipt can never advance.
	for _, skew := range []time.Duration{time.Nanosecond, 30 * time.Second, 24 * time.Hour} {
		if _, _, err := AdvanceSeen(s2, assistantwire.BackgroundSeenSurfaceMain, "main-a", now.Add(skew), now); err == nil {
			t.Fatalf("expected error on future observed_at (+%v)", skew)
		}
	}

	// Many Main Chat switches retain all session watermarks without arbitrary eviction, preserving monotonicity.
	bounded := s2
	for i := range 40 {
		sid := wireids.SessionID(fmt.Sprintf("main-%02d", i))
		at := now.Add(-time.Duration(50-i) * time.Second)
		var advErr error
		bounded, _, advErr = AdvanceSeen(bounded, assistantwire.BackgroundSeenSurfaceMain, sid, at, now)
		if advErr != nil {
			t.Fatalf("advance %s: %v", sid, advErr)
		}
	}
	if _, ok := bounded.MainSeenBySession["main-a"]; !ok {
		t.Fatalf("main-a watermark unexpectedly evicted after 40 other sessions")
	}
	if len(bounded.MainSeenBySession) != 41 {
		t.Fatalf("MainSeenBySession len = %d, want 41", len(bounded.MainSeenBySession))
	}

	// Invalid surface, missing main session ID, and zero timestamp fail closed.
	if _, _, err := AdvanceSeen(cur, assistantwire.BackgroundSeenSurface("other"), "", now, now); err == nil {
		t.Fatal("expected error on invalid surface")
	}
	if _, _, err := AdvanceSeen(cur, assistantwire.BackgroundSeenSurfaceMain, "", now.Add(-time.Second), now); err == nil {
		t.Fatal("expected error on sessionless main seen advance")
	}
	if _, _, err := AdvanceSeen(cur, assistantwire.BackgroundSeenSurfaceMain, "main-a", time.Time{}, now); err == nil {
		t.Fatal("expected error on zero observed_at")
	}
}

func TestQuietBackgroundReplyEligibleVetoesNeedsYouAndPendingInteractions(t *testing.T) {
	base := proto.Session{
		SessionID: "conv1",
		Assistant: true,
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}
	if !QuietBackgroundReplyEligible(base) {
		t.Fatal("clean idle assistant session should be eligible")
	}
	needsYou := base
	needsYou.State = proto.StateNeedsYou
	if QuietBackgroundReplyEligible(needsYou) {
		t.Fatal("QuietBackgroundReplyEligible suppressed session with StateNeedsYou and AwaitsReply=false")
	}
	pending := base
	pending.PendingInteractions = 1
	if QuietBackgroundReplyEligible(pending) {
		t.Fatal("QuietBackgroundReplyEligible suppressed session with PendingInteractions>0 and AwaitsReply=false")
	}
	awaits := base
	awaits.AwaitsReply = true
	if QuietBackgroundReplyEligible(awaits) {
		t.Fatal("QuietBackgroundReplyEligible suppressed session with AwaitsReply=true")
	}
}

func TestDetachedConclusionVetoDottedToolsAndOrdinaryToolErrors(t *testing.T) {
	noLaunch := func([]proto.Item, *proto.TaskNote) bool { return false }
	noMedia := func(proto.Item) bool { return false }

	// R11: dotted persona.inbox_post must veto detached conclusion omission.
	dottedInbox := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run patrol"},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "persona.inbox_post"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "posted"},
		{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Posted summary to inbox."},
	}
	if !HasDetachedConclusionVeto(dottedInbox, false, PersonaTool, noLaunch, noMedia) {
		t.Fatal("R11: dotted persona.inbox_post bypassed HasDetachedConclusionVeto")
	}

	// R20: ordinary non-alert tool_result with IsError:true followed by explanatory prose must veto omission.
	ordinaryErr := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run patrol"},
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: "exit status 1", IsError: true},
		{ID: "a1", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "The command failed; check logs."},
	}
	if !HasDetachedConclusionVeto(ordinaryErr, false, PersonaTool, noLaunch, noMedia) {
		t.Fatal("R20: ordinary failed tool_result bypassed HasDetachedConclusionVeto")
	}

	// R11 + R06: QuietRunItems must reject dotted persona.notify_user / persona.ask_user and clipped dispatchers.
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	prompt := proto.Item{
		ID: "p1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: "Nightly check",
		Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly check"},
	}
	matchAll := func(proto.Item, string) bool { return true }
	for _, reportTool := range []string{"persona.notify_user", "persona.ask_user", "persona.inbox_post"} {
		turn := []proto.Item{
			prompt,
			{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "u1", ToolName: reportTool},
			{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "u1", Text: "sent"},
			{ID: "c2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "u2", ToolName: "persona.schedule_run_quiet"},
			{ID: "r2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "u2", Text: `{"quiet":true}`},
		}
		if QuietRunItems(turn, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
			t.Fatalf("R11: QuietRunItems accepted dotted report tool %s", reportTool)
		}
	}
	clippedTurn := []proto.Item{
		prompt,
		{ID: "c1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "u1", ToolName: "mcp__persona__persona_tool_call",
			ToolInput: []byte(`{"name":"notify_user","zz_persona_clipped":{"note":"clipped"}}`)},
		{ID: "c2", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "u2", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "r2", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "u2", Text: `{"quiet":true}`},
	}
	if QuietRunItems(clippedTurn, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("R06/R11: QuietRunItems accepted clipped persona_tool_call")
	}

	// P1-10: QuietRunItems rejects failed persona.urgent_call, contradictory quiet receipts, error folds,
	// and ambiguous duplicate quiet results.
	failedUrgent := []proto.Item{
		prompt,
		{ID: "u1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "urg1", ToolName: "persona.urgent_call"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "urg1", Text: "denied", IsError: true},
		{ID: "q1", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true,"summary":"nothing"}`},
	}
	if QuietRunItems(failedUrgent, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("P1-10: QuietRunItems accepted turn with failed persona.urgent_call")
	}
	for _, bad := range []string{"ok", "{}", `{"quiet":false}`, `{"quiet":true,"error":"failed"}`, `{"quiet":true,"ok":false}`} {
		badReceipt := []proto.Item{
			prompt,
			{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
			{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: bad},
		}
		if QuietRunItems(badReceipt, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
			t.Fatalf("P1-10: QuietRunItems accepted invalid quiet receipt %q", bad)
		}
	}
	dupQuiet := []proto.Item{
		prompt,
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
		{ID: "qr2", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if QuietRunItems(dupQuiet, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("P1-10: QuietRunItems accepted ambiguous duplicate quiet results")
	}
	foldErrQuiet := []proto.Item{
		prompt,
		{ID: "f1", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Tools: 1, Errors: 1}},
		{ID: "q1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if QuietRunItems(foldErrQuiet, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("P1-10: QuietRunItems accepted turn containing folded tool error")
	}

	// P1-01: ExclusiveRunProvenance rejects an older-node patrol (state key only, no ScheduleRunID)
	// followed by a queued owner question and private answer.
	mixedLegacy := []proto.Item{
		prompt,
		{ID: "u-own", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Private owner question", Queued: true, ClientMsgID: "owner-q"},
		{ID: "a-own", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Private owner answer"},
	}
	if ExclusiveRunProvenance(mixedLegacy, "run-1", "state-k", func([]proto.Item) bool { return true }, noMedia) {
		t.Fatal("P1-01: ExclusiveRunProvenance accepted patrol mixed with queued owner input")
	}

	// P2-01: RecordConsumedConclusions prunes expired entries and checks freshness.
	consumed := RecordConsumedConclusions(
		map[string]time.Time{"old": now.Add(-10 * 24 * time.Hour)},
		[]string{"routine_done:conclusion:r1"},
		now,
		now.Add(-7*24*time.Hour),
	)
	if IsConsumedConclusion(consumed, "old", now.Add(-7*24*time.Hour)) {
		t.Fatal("P2-01: expired consumed conclusion was not pruned")
	}
	if !IsConsumedConclusion(consumed, "routine_done:conclusion:r1", now.Add(-7*24*time.Hour)) {
		t.Fatal("P2-01: fresh consumed conclusion not recognized")
	}

	// B07: QuietRunItems rejects queued owner-quoted relay and contradictory second schedule_run_quiet call;
	// M07: allows a recovered Read error (failed Read -> clean Read -> valid quiet receipt).
	queuedOwnerQuote := []proto.Item{
		prompt,
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
		{ID: "u-oq", Seq: 4, Role: "user", Kind: proto.KindText, Text: "Owner asks", Queued: true, Source: &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}},
		{ID: "a1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Answered owner."},
	}
	if QuietRunItems(queuedOwnerQuote, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("B07: QuietRunItems accepted queued OwnerQuoted conversation relay")
	}
	twoQuiets := []proto.Item{
		prompt,
		{ID: "q1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
		{ID: "q2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q2", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q2", Text: `{"quiet":true,"ok":false}`},
	}
	if QuietRunItems(twoQuiets, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("B07: QuietRunItems accepted contradictory second schedule_run_quiet call")
	}
	recoveredReadQuiet := []proto.Item{
		prompt,
		{ID: "rd1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rd1", ToolName: "Read", ToolInput: []byte(`{"file_path":"/tmp/status.txt"}`)},
		{ID: "rdr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rd1", Text: "ENOENT", IsError: true},
		{ID: "rd2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "rd2", ToolName: "Read", ToolInput: []byte(`{"file_path":"/tmp/status.txt"}`)},
		{ID: "rdr2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rd2", Text: "ok"},
		{ID: "q1", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if !QuietRunItems(recoveredReadQuiet, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("M07: QuietRunItems rejected recovered identical Read followed by valid quiet receipt")
	}
	// R9-04: unrelated successful command on the same tool name (Bash deploy -> Bash cat logs) stays unrecovered.
	differentBashQuiet := []proto.Item{
		prompt,
		{ID: "b1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash", ToolInput: []byte(`{"command":"deploy"}`)},
		{ID: "br1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: "exit 1", IsError: true},
		{ID: "b2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b2", ToolName: "Bash", ToolInput: []byte(`{"command":"cat logs.txt"}`)},
		{ID: "br2", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b2", Text: "log line"},
		{ID: "q1", Seq: 6, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 7, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if QuietRunItems(differentBashQuiet, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("R9-04: QuietRunItems allowed unrelated Bash command to clear failed Bash deploy")
	}
	// R9-05: non-queued patrol coalesced with owner block in the same entry (across tool_result) and legacy quote envelope fail closed.
	coalescedNonQueued := []proto.Item{
		{ID: "u#0", Seq: 10, Role: "user", Kind: proto.KindText, TS: now, Text: "Owner private ask", ClientMsgID: "own-1"},
		{ID: "u#1", Seq: 10, Role: "user", Kind: proto.KindToolResult, TS: now, ToolUseID: "prev-t", Text: "ok"},
		{ID: "u#2", Seq: 10, Role: "user", Kind: proto.KindText, TS: now, Text: "Run nightly check", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly check"}},
		{ID: "q1", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if QuietRunItems(coalescedNonQueued, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("R9-05: QuietRunItems accepted non-queued patrol coalesced with owner block")
	}
	quotedText := prompts.RenderRelay(prompts.Relay{
		FromID: "side-1", FromTitle: "Side", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "Relayed note",
		Quote: &prompts.RelayQuote{ID: "m-owner", At: now, Main: true, Text: "Private owner note"},
	})
	legacyQuotedRelay := []proto.Item{
		{ID: "rq", Seq: 1, Role: "user", Kind: proto.KindText, TS: now, Text: quotedText, Source: &proto.MessageSource{Kind: proto.SourceConversation}},
		{ID: "p2", Seq: 2, Role: "user", Kind: proto.KindText, TS: now, Queued: true, Text: "Run nightly check", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly check"}},
		{ID: "q1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if QuietRunItems(legacyQuotedRelay, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("R9-05: QuietRunItems accepted legacy quoted relay without explicit OwnerQuoted flag")
	}
	// R9-16: ordinary Bash output containing {"state":"open"} must not veto valid quiet runs.
	bashOpenStateQuiet := []proto.Item{
		prompt,
		{ID: "b1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr view --json state"}`)},
		{ID: "br1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", Text: `{"state":"open"}`},
		{ID: "q1", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "q1", ToolName: "persona.schedule_run_quiet"},
		{ID: "qr1", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true}`},
	}
	if !QuietRunItems(bashOpenStateQuiet, now, time.Minute, "Nightly check", "schedule_run_quiet", matchAll) {
		t.Fatal("R9-16: ordinary Bash output with {\"state\":\"open\"} vetoed a valid quiet run")
	}

	// B08 + R9-07 + Carbon P1-1: QuietReplyMatchesSession and QuietReplyBoundToSession preserve default-off
	// parity (!strictMain), reject stale/mismatched/degraded strictMain evidence, handle trailing unanswered
	// relays, silent tool-only / folded-placeholder rounds after earlier turns, and hooks.Snippet multi-line LastText.
	sessA := proto.Session{SessionID: "main", Status: proto.StatusIdle, Rev: 10, UpdatedAt: now, LastText: "Here is your private answer."}
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
	if !QuietReplyMatchesSession(sessA, false, func() (proto.Session, bool) {
		return proto.Session{SessionID: "main", Status: proto.StatusWorking, Rev: 11, UpdatedAt: now.Add(time.Second)}, true
	}) {
		t.Fatal("Carbon P1-1: default-off (!strictMain) QuietReplyMatchesSession must preserve merge-base parity")
	}
	if !QuietReplyBoundToSession(sessA, nil, false) {
		t.Fatal("Carbon P1-1: default-off (!strictMain) QuietReplyBoundToSession must preserve merge-base parity")
	}
	if QuietReplyMatchesSession(sessA, true, func() (proto.Session, bool) {
		return proto.Session{SessionID: "main", Status: proto.StatusIdle, Rev: 11, UpdatedAt: now.Add(time.Second)}, true
	}) {
		t.Fatal("B08: QuietReplyMatchesSession allowed stale session whose Rev advanced")
	}
	if QuietReplyBoundToSession(sessA, []proto.Item{
		{ID: "u-other", Seq: 19, Role: "user", Kind: proto.KindText, TS: now, Source: convSrc, Text: "Peer update"},
		{ID: "a-other", Seq: 20, Role: "assistant", Kind: proto.KindText, TS: now, Text: "Routine relay finished."},
	}, true) {
		t.Fatal("R9-07: QuietReplyBoundToSession accepted transcript tail whose reply text mismatched settled owner LastText")
	}
	if QuietReplyBoundToSession(sessA, []proto.Item{
		{ID: "u-late", Seq: 19, Role: "user", Kind: proto.KindText, TS: now.Add(9 * time.Second), Source: convSrc, Text: "Peer update"},
		{ID: "a-late", Seq: 20, Role: "assistant", Kind: proto.KindText, TS: now.Add(10 * time.Second), Text: "Here is your private answer."},
	}, true) {
		t.Fatal("R9-07: QuietReplyBoundToSession accepted transcript tail newer than settled UpdatedAt")
	}
	if !QuietReplyBoundToSession(sessA, []proto.Item{
		{ID: "u-match", Seq: 18, Role: "user", Kind: proto.KindText, TS: now, Source: convSrc, Text: "Peer update"},
		{ID: "a-match", Seq: 19, Role: "assistant", Kind: proto.KindText, TS: now, Text: "Here is your private answer. Full details follow."},
	}, true) {
		t.Fatal("R9-07: QuietReplyBoundToSession rejected matching settled reply")
	}
	// Carbon P1-1 (a): settled routine reply followed by a trailing unanswered relay.
	if !QuietReplyBoundToSession(
		proto.Session{SessionID: "main", Status: proto.StatusDone, Rev: 12, UpdatedAt: now, LastText: "Verification passed."},
		[]proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: now.Add(-2 * time.Second), Source: convSrc, Text: "Report result"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: now, Text: "Verification passed."},
			{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, TS: now.Add(5 * time.Second), Source: convSrc, Text: "Another report"},
		}, true,
	) {
		t.Fatal("Carbon P1-1: QuietReplyBoundToSession rejected settled routine reply with trailing unanswered relay")
	}
	// Carbon P1-1 (b): earlier owner reply at T1 + silent schedule_run_quiet round settling at T2 > T1 passes,
	// while a stale owner session snapshot still at T1 is rejected.
	t1, t2 := now.Add(-time.Minute), now
	silentAfterOwner := []proto.Item{
		{ID: "ou1", Seq: 1, Role: "user", Kind: proto.KindText, TS: t1.Add(-time.Second), ClientMsgID: "owner-1", Text: "Deploy status?"},
		{ID: "oa1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t1, Text: "Deploy is healthy."},
		{ID: "p1", Seq: 3, Role: "user", Kind: proto.KindText, TS: t2.Add(-time.Second), Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Patrol"}, Text: "Check"},
		{ID: "q1", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, TS: t2, ToolUseID: "q-1", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "qr1", Seq: 5, Role: "user", Kind: proto.KindToolResult, TS: t2, ToolUseID: "q-1", Text: `{"quiet":true}`},
	}
	if !QuietReplyBoundToSession(proto.Session{SessionID: "main", Status: proto.StatusDone, Rev: 14, UpdatedAt: t2, LastText: "Deploy is healthy."}, silentAfterOwner, true) {
		t.Fatal("Carbon P1-1: QuietReplyBoundToSession rejected silent schedule_run_quiet round settling after earlier speaking turn")
	}
	if QuietReplyBoundToSession(proto.Session{SessionID: "main", Status: proto.StatusDone, Rev: 13, UpdatedAt: t1, LastText: "Deploy is healthy."}, silentAfterOwner, true) {
		t.Fatal("Carbon P1-1: QuietReplyBoundToSession accepted stale owner session snapshot at T1 against newer silent round at T2")
	}
	// Folded placeholder KindThinking ("No response requested.") after earlier speaking turn also binds cleanly at T2 > T1.
	foldedPlaceholderAfterOwner := append(append([]proto.Item(nil), silentAfterOwner...),
		proto.Item{ID: "th1", Seq: 6, Role: "assistant", Kind: proto.KindThinking, TS: t2, Text: "No response requested."},
	)
	if !QuietReplyBoundToSession(proto.Session{SessionID: "main", Status: proto.StatusDone, Rev: 15, UpdatedAt: t2, LastText: "Deploy is healthy."}, foldedPlaceholderAfterOwner, true) {
		t.Fatal("Carbon P1-1: QuietReplyBoundToSession rejected folded-placeholder silent round settling after earlier speaking turn")
	}
	// Carbon P1-1 (c): multi-line markdown reply matches hooks.Snippet-collapsed LastText with ellipsis.
	multiLine := "Summary of checks:\n\n- Build: green\n- Lint:   clean\n" + strings.Repeat("details ", 40)
	snippetWant := "Summary of checks: - Build: green - Lint: clean " + strings.Repeat("details ", 18) + "…"
	if !QuietReplyBoundToSession(
		proto.Session{SessionID: "main", Status: proto.StatusDone, Rev: 16, UpdatedAt: now, LastText: snippetWant},
		[]proto.Item{
			{ID: "u-ml", Seq: 1, Role: "user", Kind: proto.KindText, TS: now.Add(-time.Second), Source: convSrc, Text: "Report"},
			{ID: "a-ml", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: now, Text: multiLine},
		}, true,
	) {
		t.Fatal("Carbon P1-1: QuietReplyBoundToSession rejected multi-line markdown reply against hooks.Snippet LastText")
	}
	// Carbon P2-1: schedule_failed conclusions are recognized alongside routine_done across consumption helpers.
	type rec struct {
		tool, once string
		id         int64
	}
	recs := []rec{
		{tool: CardRoutineDone, once: CardRoutineDone + ":conclusion:r1", id: 1},
		{tool: CardScheduleFailed, once: CardScheduleFailed + ":conclusion:r2", id: 2},
	}
	var marked []string
	failed := MarkConsumedConclusionRuns(recs, func(r rec) string { return r.tool }, func(r rec) string { return r.once }, func(id string) bool {
		marked = append(marked, id)
		return id != "r2"
	})
	if len(marked) != 2 || len(failed) != 1 || failed[0] != CardScheduleFailed+":conclusion:r2" {
		t.Fatalf("Carbon P2-1: expected both routine_done and schedule_failed marked, got marked=%v failed=%v", marked, failed)
	}
	if got := CollectConclusionOnceIDs(recs, func(r rec) string { return r.tool }, func(r rec) string { return r.once }); len(got) != 2 {
		t.Fatalf("Carbon P2-1: expected CollectConclusionOnceIDs to include schedule_failed, got %v", got)
	}
	// B10: NextMonotonicTime advances strictly past an already-published sibling timestamp.
	if got := NextMonotonicTime(now.Add(-time.Second), now); !got.After(now) {
		t.Fatalf("B10: NextMonotonicTime(%v, %v) = %v, want strictly after %v", now.Add(-time.Second), now, got, now)
	}
}
