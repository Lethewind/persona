package supervisequeue

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHoldForSession(t *testing.T) {
	row := proto.Session{Status: proto.StatusIdle, TurnErrorCode: proto.TurnErrorContextStalled}
	if !HoldForSession(&row, true, false) || HoldForSession(&row, false, false) {
		t.Fatal("a stalled context should hold only supervision")
	}
	row.TurnErrorCode = ""
	if HoldForSession(&row, true, false) {
		t.Fatal("supervision must resume after recovery")
	}
	row.Status = proto.StatusBlocked
	if !HoldForSession(&row, false, true) || HoldForSession(&row, true, false) {
		t.Fatal("a blocked request should hold only its continuation")
	}

	now := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	held := map[string]time.Duration{}
	limited := proto.Session{
		Status:            proto.StatusIdle,
		TurnError:         "⚠ Individual quota reached. Resets in 24h.",
		TurnErrorKind:     proto.TurnErrorUsageLimit,
		TurnErrorResetsAt: &future,
	}
	if !HoldForSessionInto(held, "conv1", &limited, true, false, now) {
		t.Fatal("supervision should be held while stopped on an active usage limit")
	}
	if got, want := held["conv1"], future.Add(usagelimit.ResumeGrace).Sub(now); got != want {
		t.Fatalf("held retry wait = %v, want %v", got, want)
	}
	if HoldForSessionAt(&limited, false, false, now) {
		t.Fatal("usage limit hold should apply to supervision deliveries only")
	}
	if HoldForSessionAt(&limited, true, false, future.Add(usagelimit.ResumeGrace)) {
		t.Fatal("supervision should resume once usage-limit reset grace elapses")
	}

	working := limited
	working.Status = proto.StatusWorking
	if HoldForSessionAt(&working, true, false, now) {
		t.Fatal("active working turn must not be treated as stopped on usage_limit")
	}

	unknownReset := proto.Session{
		Status:        proto.StatusIdle,
		TurnError:     "⚠ Individual quota reached.",
		TurnErrorKind: proto.TurnErrorUsageLimit,
	}
	held = map[string]time.Duration{}
	if !HoldForSessionInto(held, "conv-unknown", &unknownReset, true, false, now) {
		t.Fatal("usage limit without reset timestamp must still hold supervision")
	}
	if got := held["conv-unknown"]; got != UsageLimitUnknownRecheck {
		t.Fatalf("unknown reset retry wait = %v, want %v", got, UsageLimitUnknownRecheck)
	}
	shorter := time.Minute
	held["conv-unknown"] = shorter
	if !HoldForSessionInto(held, "conv-unknown", &unknownReset, true, false, now) {
		t.Fatal("usage limit without reset timestamp must hold supervision with existing wait")
	}
	if got := held["conv-unknown"]; got != shorter {
		t.Fatalf("unknown reset overwrote shorter wait: got %v, want %v", got, shorter)
	}
}

func TestRelayRankInWithUrgentPriority(t *testing.T) {
	if !(RankAnswer < RankDecision && RankDecision < RankUrgentP0 && RankUrgentP0 < RankUrgent &&
		RankUrgent < RankReport && RankReport < RankHandover && RankHandover < RankOther) {
		t.Fatalf("unexpected rank order: %d %d %d %d %d %d %d",
			RankAnswer, RankDecision, RankUrgentP0, RankUrgent, RankReport, RankHandover, RankOther)
	}
	// Default OFF: urgent/p0 conversation_send ranks as RankOther.
	if got := RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, relaypriority.P0, false); got != RankOther {
		t.Fatalf("default-off p0 rank = %d, want RankOther (%d)", got, RankOther)
	}
	if got := RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, relaypriority.Urgent, false); got != RankOther {
		t.Fatalf("default-off urgent rank = %d, want RankOther (%d)", got, RankOther)
	}
	if got := RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, "", false); got != RankOther {
		t.Fatalf("normal conversation_send rank = %d, want RankOther (%d)", got, RankOther)
	}
	if got := RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, relaypriority.P0, true); got != RankUrgentP0 {
		t.Fatalf("enabled p0 rank = %d, want RankUrgentP0 (%d)", got, RankUrgentP0)
	}
	if got := RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, relaypriority.Urgent, true); got != RankUrgent {
		t.Fatalf("enabled urgent rank = %d, want RankUrgent (%d)", got, RankUrgent)
	}
	if got := RelayRankInWith("notice", "ask_answer", "notice", "", false, false, relaypriority.P0, true); got != RankReport {
		t.Fatalf("notice rank = %d, want RankReport (%d)", got, RankReport)
	}
}

func TestPriorityOvertakesRoutineWorkButNotDecision(t *testing.T) {
	now := time.Unix(500, 0)
	items := []RelayCandidate{
		NewRelayCandidate(0, false, false, false, RankOther, now.Add(-time.Minute)),
		NewRelayCandidate(0, false, false, true, RankUrgentP0, now),
		NewRelayCandidate(0, false, false, false, RankDecision, now),
	}
	if idx, _ := PickRelayIndex(items, now, 5*time.Minute, true); idx != 2 {
		t.Fatalf("picked index %d, want the pending decision", idx)
	}
	if idx, _ := PickRelayIndex(items[:2], now, 5*time.Minute, true); idx != 1 {
		t.Fatalf("picked index %d, want the p0 ahead of routine work when enabled", idx)
	}
	if idx, _ := PickRelayIndex(items[:2], now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("picked index %d, want routine FIFO when priority is disabled", idx)
	}
}

func TestRelayRanksByMessageKind(t *testing.T) {
	const answer, supervise, notice = "ask_answer", "supervise", "task_notice"
	for _, tc := range []struct {
		tool, state string
		urgent      bool
		rank        int
	}{
		{answer, "", false, RankAnswer},
		{supervise, "", true, RankDecision},
		{notice, "needs", false, RankDecision},
		{notice, "interrupted", false, RankDecision},
		{notice, "failed", false, RankDecision},
		{notice, "done", false, RankReport},
		{supervise, "", false, RankOther},
		{"conversation_send", "", false, RankOther},
		{"spawn_notice", "", false, RankOther},
		{"task_end", "", false, RankOther},
	} {
		decision := DecisionWaiting(tc.tool, tc.state, answer, supervise, notice, tc.urgent, false)
		if decision != (tc.rank == RankAnswer || tc.rank == RankDecision) {
			t.Errorf("%s %q: waits on a decision = %v", tc.tool, tc.state, decision)
		}
		for _, lead := range []bool{false, true} {
			if got := RelayRankInWith(tc.tool, answer, notice, "", decision, lead, "", false); got != tc.rank {
				t.Errorf("%s %q (lead=%v): rank = %d, want %d", tc.tool, tc.state, lead, got, tc.rank)
			}
		}
	}
	for _, lead := range []bool{false, true} {
		want := RankOther
		if lead {
			want = RankHandover
		}
		if got := RelayRankInWith("conversation_send", answer, notice, "handover_1", false, lead, "", false); got != want {
			t.Errorf("handover (lead=%v): rank = %d, want %d", lead, got, want)
		}
	}
}

func TestRelayHoldWithPresenceAndOwnerTurnProtection(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)

	// Normal messages do not wait for a post-owner quiet window.
	wait, rel := RelayHoldWith(
		time.Time{}, t0.Add(30*time.Second),
		false, false, false, false, false, false, true,
		time.Time{}, t0,
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		false, false,
	)
	if wait != 0 || rel {
		t.Fatalf("normal idle hold = (%v, %v), want (0, false)", wait, rel)
	}

	// Urgent messages use the same immediate idle delivery.
	wait, rel = RelayHoldWith(
		time.Time{}, t0.Add(30*time.Second),
		false, false, false, false, false, false, true,
		time.Time{}, t0,
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		true, false,
	)
	if wait != 0 || rel {
		t.Fatalf("urgent quiet skip = (%v, %v), want (0, false)", wait, rel)
	}

	// Active owner turn remains protected even for urgent messages without a verified owner quote.
	wait, rel = RelayHoldWith(
		time.Time{}, t0.Add(10*time.Second),
		false, true, true, false, false, false, false,
		t0, time.Time{},
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		true, false,
	)
	if wait <= 0 || rel {
		t.Fatalf("active owner turn must hold unquoted urgent message, got (%v, %v)", wait, rel)
	}

	// Verified owner quote with urgent relay enabled may bypass active owner turn gate.
	wait, rel = RelayHoldWith(
		time.Time{}, t0.Add(10*time.Second),
		false, true, true, false, false, false, false,
		t0, time.Time{},
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		true, true,
	)
	if wait != 0 || rel {
		t.Fatalf("owner-quoted urgent message should bypass turn gate, got (%v, %v)", wait, rel)
	}

	// Rate-limit due time still holds even when urgentSkips is true.
	wait, rel = RelayHoldWith(
		t0.Add(2*time.Minute), t0.Add(30*time.Second),
		false, false, false, false, false, false, false,
		time.Time{}, time.Time{},
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		true, true,
	)
	if wait != 90*time.Second || rel {
		t.Fatalf("rate-limit due hold = (%v, %v), want (90s, false)", wait, rel)
	}

	// Expired owner turn releases cleanly.
	wait, rel = RelayHoldWith(
		time.Time{}, t0.Add(2*time.Minute),
		false, true, false, false, false, false, false,
		t0, time.Time{},
		time.Minute, 30*time.Minute, 2*time.Minute,
		false, time.Time{}, 5*time.Minute,
		false, time.Time{}, 10*time.Minute,
		false, false,
	)
	if wait != 0 || !rel {
		t.Fatalf("expired owner turn = (%v, %v), want (0, true)", wait, rel)
	}
}

func TestPickRelayIndexUrgentAndDefaultOff(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	now := t0.Add(10 * time.Minute) // older normal message is past maxWait (5m)

	items := []RelayCandidate{
		NewRelayCandidate(0, false, false, false, RankOther, t0),                         // aged normal message
		NewRelayCandidate(0, false, false, true, RankUrgent, now.Add(-time.Minute)),      // urgent
		NewRelayCandidate(0, false, false, true, RankUrgentP0, now.Add(-10*time.Second)), // p0
		NewRelayCandidate(0, false, false, true, RankUrgentP0, now.Add(-5*time.Second)),  // second p0 (FIFO behind idx 2)
	}

	// With urgentRelay enabled, p0 jumps ahead of fresh normal work and urgent, preserving FIFO among p0s.
	freshItems := append([]RelayCandidate(nil), items...)
	freshItems[0].queuedSince = now.Add(-time.Minute)
	if idx, _ := PickRelayIndex(freshItems, now, 5*time.Minute, true); idx != 2 {
		t.Fatalf("PickRelayIndex(urgentRelay=true with fresh normal) = %d, want 2 (first p0)", idx)
	}
	// Once normal work reaches maxWait, it gets a turn even while urgent work keeps arriving.
	if idx, _ := PickRelayIndex(items, now, 5*time.Minute, true); idx != 0 {
		t.Fatalf("PickRelayIndex(urgentRelay=true with aged normal) = %d, want 0 (aged normal)", idx)
	}

	// With urgentRelay disabled, every candidate keeps normal rank and the aged normal message wins.
	if idx, _ := PickRelayIndex(items, now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("PickRelayIndex(urgentRelay=false with p0) = %d, want 0 (normal FIFO)", idx)
	}
	if idx, _ := PickRelayIndex(items[:2], now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("PickRelayIndex(urgentRelay=false with urgent) = %d, want 0 (normal FIFO)", idx)
	}
	// With urgentRelay disabled and no explicit priority, normal aged message wins FIFO.
	offItems := []RelayCandidate{
		NewRelayCandidate(0, false, false, false, RankOther, t0),
		NewRelayCandidate(0, false, false, false, RankOther, now.Add(-time.Minute)),
	}
	if idx, _ := PickRelayIndex(offItems, now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("PickRelayIndex(urgentRelay=false) = %d, want 0", idx)
	}

	// Owner answer still beats urgent conversation_send.
	ownerItems := []RelayCandidate{
		NewRelayCandidate(0, false, false, true, RankUrgentP0, t0),
		NewRelayCandidate(0, false, true, false, RankAnswer, now),
	}
	if idx, _ := PickRelayIndex(ownerItems, now, 5*time.Minute, true); idx != 1 {
		t.Fatalf("PickRelayIndex owner vs p0 = %d, want 1 (owner)", idx)
	}

	// When all candidates are held, PickRelayIndex returns -1 and the shortest hold.
	heldItems := []RelayCandidate{
		NewRelayCandidate(2*time.Minute, false, false, false, RankOther, t0),
		NewRelayCandidate(30*time.Second, false, false, true, RankUrgent, now),
	}
	if idx, wait := PickRelayIndex(heldItems, now, 5*time.Minute, true); idx != -1 || wait != 30*time.Second {
		t.Fatalf("PickRelayIndex all held = (%d, %v), want (-1, 30s)", idx, wait)
	}
}

func TestRenderRelayQueueTimeoutLocales(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	cases := []struct {
		lang       i18n.Lang
		promptLang string
		want       string
	}{
		{i18n.En, "English", "5 minutes"},
		{i18n.ZhHans, "", "5 分钟"},
		{i18n.Ja, "Japanese", "5 分"},
	}
	for _, tc := range cases {
		out := RenderRelayQueueTimeout(
			tc.lang, tc.promptLang, time.UTC,
			"conv-2", "Worker", "check deploy status", t0, 5*time.Minute,
			true, false, false, false, false, 2, 3, "",
		)
		if !strings.Contains(out, "conv-2") || !strings.Contains(out, "check deploy status") || !strings.Contains(out, tc.want) {
			t.Fatalf("RenderRelayQueueTimeout(%v) = %q, want conv-2, excerpt, and %q", tc.lang, out, tc.want)
		}
	}
}

func TestMsgBackoffPrecedence(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	if got := MsgBackoff(time.Minute, 30*time.Second, 0, false, time.Time{}, time.Time{}, t0); got != time.Minute {
		t.Fatalf("setupWait precedence = %v, want 1m", got)
	}
	if got := MsgBackoff(0, 30*time.Second, 2*time.Minute, true, t0.Add(-30*time.Second), t0.Add(-10*time.Second), t0); got != 90*time.Second {
		t.Fatalf("stuck failedAt precedence = %v, want 90s", got)
	}
	if got := MsgBackoff(0, 30*time.Second, 0, false, time.Time{}, t0.Add(-10*time.Second), t0); got != 20*time.Second {
		t.Fatalf("msgFailedAt backoff = %v, want 20s", got)
	}
}

func TestRelayDeliveryQueuedGapSchedule(t *testing.T) {
	const relayLookGap = 10 * time.Second

	cases := []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{0, relayLookGap},
		{59 * time.Second, relayLookGap},
		{time.Minute, 30 * time.Second},
		{4*time.Minute + 59*time.Second, 30 * time.Second},
		{5 * time.Minute, time.Minute},
		{9 * time.Minute, time.Minute},
		{9*time.Minute + 30*time.Second, 30 * time.Second},
		{9*time.Minute + 55*time.Second, relayLookGap},
	}
	for _, tc := range cases {
		if got := DeliveryQueuedGap(tc.elapsed, relayLookGap, 10*time.Minute); got != tc.want {
			t.Errorf("DeliveryQueuedGap(%s) = %s, want %s", tc.elapsed, got, tc.want)
		}
	}
}
