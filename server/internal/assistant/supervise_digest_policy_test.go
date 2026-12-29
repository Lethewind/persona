//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestSupervisionDigestDefaultsAndLegacyCompatibility(t *testing.T) {
	if got := supervisionDigestPolicyOf(Settings{}); got.Enabled || got.Batch != 0 ||
		got.TodoInterval != 0 || got.DedupWindow != 0 {
		t.Fatalf("fresh settings enabled the digest: %+v", got)
	}
	legacy := 45
	if got := supervisionDigestPolicyOf(Settings{SupervisionBatchMinutes: &legacy}); got.Enabled || got.Batch != 45*time.Minute {
		t.Fatalf("unset master must preserve the legacy manager interval: %+v", got)
	}
	failSupervisionIf(t, supervisionDigestSwitchOn(Settings{SupervisionBatchMinutes: &legacy}), "an unset new master must not display the unified policy as enabled")
	off := false
	if got := supervisionDigestPolicyOf(Settings{SupervisionDigestEnabled: &off, SupervisionBatchMinutes: &legacy}); got.Enabled || got.Batch != 0 {
		t.Fatalf("explicit off must disable the optional interval: %+v", got)
	}
	on := true
	if got := supervisionDigestPolicyOf(Settings{SupervisionDigestEnabled: &on}); !got.Enabled ||
		got.Batch != 10*time.Minute || got.TodoInterval != 10*time.Minute || got.DedupWindow != 30*time.Minute {
		t.Fatalf("enabled defaults = %+v", got)
	}
	zero := 0
	if got := supervisionDigestPolicyOf(Settings{SupervisionDigestEnabled: &on, SupervisionBatchMinutes: &zero,
		SupervisionTodoIntervalMinutes: &zero, SupervisionDedupWindowMinutes: &zero}); got.Batch != 0 || got.TodoInterval != 0 || got.DedupWindow != 0 {
		t.Fatalf("explicit zero values must stay zero: %+v", got)
	}
}

func TestSupervisionDigestProtectedSignalsNeverWait(t *testing.T) {
	// These are the user's four immediate classes plus decisions, failures and acceptance. The latest custody rules
	// also classify ordinary review and done reports as Return; this test fails if batching swallows them again.
	cases := map[string]superviseSignal{
		"agent replies settled": {Kind: sigAgentSendReplies},
		"ready for acceptance":  {Kind: sigReview},
		"parked time reached":   {Kind: sigParkedDue},
		"agent reports done":    {Kind: sigReport, Report: upReportDone},
		"owner decision":        {Kind: sigDecide},
		"needs user":            {Kind: sigNeedsYou},
		"blocked report":        {Kind: sigReport, Report: upReportBlocked},
		"start failure":         {Kind: sigFailed},
		"P0 decision":           {Kind: sigStuckEscalated},
		"explicit P0 notice":    {Kind: sigNoProgress, P0: true},
	}
	for name, g := range cases {
		if !g.immediate() {
			t.Errorf("%s (%s/%s) is not immediate", name, g.Kind, g.Report)
		}
	}
	for _, g := range []superviseSignal{{Kind: sigStalled}, {Kind: sigNoProgress}, {Kind: sigLoopNoop}, {Kind: sigCheck}} {
		if g.immediate() {
			t.Errorf("routine %s became immediate without a reason", g.Kind)
		}
	}
}

func TestGoldenSupervisionDigestUrgencyLanguages(t *testing.T) {
	for _, l := range []string{"en", "zh-Hans", "ja"} {
		golden(t, "supervision_digest_urgency."+l, prompts.RenderSupervisionDigestUrgency(answerLanguage(l)))
	}
}

func TestSupervisionDigestSettingsPut(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{
		`{"supervision_todo_interval_minutes":-1}`, `{"supervision_todo_interval_minutes":1441}`,
		`{"supervision_dedup_window_minutes":2.5}`, `{"supervision_dedup_window_minutes":"30"}`,
	} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"supervision_digest_enabled":true,"supervision_batch_minutes":15,"supervision_todo_interval_minutes":7,"supervision_dedup_window_minutes":9}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	v := s.settings(context.Background())
	if !v.supervisionDigestOn() || supervisionBatchMinutesOf(v) != 15 ||
		supervisionTodoIntervalMinutesOf(v) != 7 || supervisionDedupWindowMinutesOf(v) != 9 {
		t.Fatalf("settings not persisted: %+v", v)
	}
	if rec := put(`{"notes":"unrelated"}`); rec.Code != http.StatusOK {
		t.Fatalf("partial PUT: %d %s", rec.Code, rec.Body.String())
	}
	v = s.settings(context.Background())
	failSupervisionIf(t, !v.supervisionDigestOn() || supervisionTodoIntervalMinutesOf(v) != 7, "partial PUT reset digest settings")
}

func TestSupervisionDigestSameTodoHoldDoesNotBlockOthers(t *testing.T) {
	s := withKnowledge(&Service{})
	s.supervise.init()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s.supervise.todoTold[supervisionTodoToldKey("lead", "cooling")] = now.Add(-time.Minute)
	groups := map[string][]superviseSignal{"lead": {
		{Todo: "cooling", Kind: sigNoProgress, Key: "a", At: now},
		{Todo: "fresh", Kind: sigNoProgress, Key: "b", At: now},
	}}
	order := s.gateDigestBatchesForPolicy(context.Background(), []string{"lead"}, groups, now,
		supervisionDigestPolicy{Enabled: true, Batch: 0, TodoInterval: 10 * time.Minute, DedupWindow: 30 * time.Minute}, 0)
	failSupervisionIf(t, len(order) != 1 || len(groups["lead"]) != 1 || groups["lead"][0].Todo != "fresh", "fresh task was blocked by another task's cooldown: order=%v groups=%+v", order, groups)
	if _, waiting := s.supervise.pending["cooling|no_progress"]; !waiting {
		t.Fatal("cooling to-do was not returned to pending")
	}
	if !s.supervise.pending["cooling|no_progress"].batchUntil.Equal(now.Add(9 * time.Minute)) {
		t.Fatalf("cooling deadline = %v", s.supervise.pending["cooling|no_progress"].batchUntil)
	}
}

func TestSupervisionDigestModelFailureReleasesBeforeMergeWindow(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	stopSupervisionTimers(s)
	s.supervise.init()
	s.digestUrgencyModel = &cannedJSON{err: errors.New("model timeout")}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	groups := map[string][]superviseSignal{"lead": {
		{Todo: "task", Kind: sigReviewNudge, Key: "nudge", At: now, Detail: "needs a look"},
	}}
	order := s.gateDigestBatchesForPolicy(context.Background(), []string{"lead"}, groups, now,
		supervisionDigestPolicy{Enabled: true, Batch: time.Hour, TodoInterval: 10 * time.Minute}, 0)
	if len(order) != 1 || len(groups["lead"]) != 1 || !s.supervise.pendingEmptyForTest() {
		t.Fatalf("model failure was held for the merge window: order=%v groups=%+v pending=%+v", order, groups, s.supervise.pending)
	}
}

func (b *superviseBook) pendingEmptyForTest() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending) == 0
}

func TestSupervisionDigestHighPriorityReleasesWholeRecipient(t *testing.T) {
	s := withKnowledge(&Service{})
	s.supervise.init()
	s.todos.todos = map[string]*Todo{
		"urgent": {ID: "urgent", Priority: "P0"},
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s.supervise.batch["lead"] = now.Add(time.Hour)
	s.supervise.pending["other|no_progress"] = superviseSignal{Todo: "other", Kind: sigNoProgress, Key: "b",
		At: now, batchTo: "lead", batchUntil: now.Add(time.Hour)}
	groups := map[string][]superviseSignal{"lead": {
		{Todo: "urgent", Kind: sigNoProgress, Key: "a", At: now},
		{Todo: "other", Kind: sigNoProgress, Key: "b", At: now},
	}}
	order := s.gateDigestBatchesForPolicy(context.Background(), []string{"lead"}, groups, now,
		supervisionDigestPolicy{Enabled: true, Batch: time.Hour, TodoInterval: 10 * time.Minute}, 0)
	if len(order) != 1 || len(groups["lead"]) != 2 || len(s.supervise.pending) != 0 {
		t.Fatalf("P0 did not release the whole recipient digest: order=%v groups=%+v pending=%+v", order, groups, s.supervise.pending)
	}
}

func TestSupervisionDigestPriorityPromotionOverridesRoutineVerdict(t *testing.T) {
	s := withKnowledge(&Service{})
	s.supervise.init()
	s.todos.todos = map[string]*Todo{"urgent": {ID: "urgent", Priority: "high"}}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	g := superviseSignal{Todo: "urgent", Kind: sigNoProgress, Key: "a", At: now,
		digestUrgency: supervisionUrgencyRoutine, batchTo: "lead", batchUntil: now.Add(time.Hour)}
	s.supervise.pending[g.id()] = g
	s.refreshPendingDigestPriority()
	got := s.supervise.pending[g.id()]
	failSupervisionIf(t, !got.digestAtOnce() || got.digestUrgency != supervisionUrgencyImmediate, "priority promotion did not override the routine verdict: %+v", got)
	wait, ok := digestWaitForPolicy(now, []superviseSignal{got}, superviseTimings{gather: time.Second})
	failSupervisionIf(t, !ok || wait > time.Second, "promoted notice still waits for its old batch: %v %v", wait, ok)
}

func TestNoteDigestRoutineTodosSkipsImmediateWakes(t *testing.T) {
	s := withKnowledge(&Service{})
	s.supervise.init()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	policy := supervisionDigestPolicy{Enabled: true, TodoInterval: 10 * time.Minute}
	s.noteDigestRoutineTodos("lead", []superviseSignal{
		{Todo: "failure", Kind: sigFailed},
		{Todo: "urgent", Kind: sigNoProgress, digestUrgency: supervisionUrgencyImmediate},
	}, now, policy)
	if len(s.supervise.todoTold) != 0 {
		t.Fatalf("an immediate wake started the same-to-do cooldown: %+v", s.supervise.todoTold)
	}
	s.noteDigestRoutineTodos("lead", []superviseSignal{
		{Todo: "routine", Kind: sigNoProgress, digestUrgency: supervisionUrgencyRoutine},
	}, now, policy)
	if got := s.supervise.todoTold[supervisionTodoToldKey("lead", "routine")]; !got.Equal(now) {
		t.Fatalf("routine wake did not record its own task: %v", got)
	}
}

func TestSupervisionDigestDedupWindowAppliesOnlyToOrdinaryNotices(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	entry := prompts.SuperviseEntry{ID: "todo_a", Kind: sigNoProgress, Last: "unchanged"}
	g := superviseSignal{Todo: "todo_a", Kind: sigNoProgress, Key: "sweep-1"}
	key, hash := digestFingerprint(entry, g)
	ack := func(at time.Time, routine bool) {
		b := &s.supervise
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.dedup == nil {
			b.dedup = map[string]superviseFingerprint{}
		}
		b.dedup[key] = superviseFingerprint{Hash: hash, At: at, Todo: g.Todo, Routine: routine}
	}
	ack(now, false)
	if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(time.Hour)); err != nil || len(out) != 0 {
		t.Fatalf("default-off task-bound fingerprint changed: %d, %v", len(out), err)
	}
	on := true
	window := 5
	setSettings(t, s, func(v *Settings) {
		v.SupervisionDigestEnabled = &on
		v.SupervisionDedupWindowMinutes = &window
	})
	ack(now, true)
	if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(6*time.Minute)); err != nil || len(out) != 1 {
		t.Fatalf("configured 5m window did not expire the routine fingerprint: %d, %v", len(out), err)
	}
	zero := 0
	setSettings(t, s, func(v *Settings) { v.SupervisionDedupWindowMinutes = &zero })
	if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(7*time.Minute)); err != nil || len(out) != 1 {
		t.Fatalf("zero window must not suppress a routine fingerprint by elapsed time: got %d, %v", len(out), err)
	}
	entry.Last = "new routine progress wording"
	if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(8*time.Minute)); err != nil || len(out) != 1 {
		t.Fatalf("zero window suppressed a new routine fingerprint: %d, %v", len(out), err)
	}
}

func TestDigestOffIgnoresUrgencyVerdicts(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	p := superviseTimings{gather: time.Second, every: 10 * time.Minute, urgent: time.Minute}
	held := []superviseSignal{{Kind: sigNoProgress, At: now, digestUrgency: supervisionUrgencyImmediate}}
	legacyWait, legacyOK := digestWaitWithUrgency(now, now, held, p, false)
	enabledWait, enabledOK := digestWaitWithUrgency(now, now, held, p, true)
	failSupervisionIf(t, !legacyOK || legacyWait != p.every, "legacy scheduler treated a stale urgency verdict as immediate: %v %v", legacyWait, legacyOK)
	failSupervisionIf(t, !enabledOK || enabledWait != p.gather, "enabled digest urgency must release at the gather: %v %v", enabledWait, enabledOK)
	heldForBatch := superviseSignal{Kind: sigNoProgress, batchUntil: now.Add(time.Hour),
		digestUrgency: supervisionUrgencyImmediate}
	failSupervisionIf(t, !supervisionBatchDeferred(heldForBatch, now, false), "off policy let a stale immediate verdict bypass the legacy batch deadline")
	failSupervisionIf(t, supervisionBatchDeferred(heldForBatch, now, true), "enabled policy did not honor its immediate verdict")
}

func (v Settings) supervisionDigestOn() bool {
	return v.SupervisionDigestEnabled != nil && *v.SupervisionDigestEnabled
}
