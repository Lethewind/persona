package models

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLimitFallbackTargetUsesCachedModelAndScope(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	s, f, store := modelService(t)
	if err := store.PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{"server": {
		{Name: "snapshot", Model: "carbon", QuotaScope: "shared"},
		{Name: "listed", Model: "neon", QuotaScope: "old"},
	}}); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "managed", Model: "carbon"}})
	raw, err := json.Marshal(MachineLauncherListing{Launchers: []proto.LauncherEnvelope{
		{Name: "listed", Model: "carbon", QuotaScope: "shared"},
		{Name: "managed", Model: "neon", QuotaScope: "shared"},
		{Name: "catalog", Model: "neon", QuotaScope: "shared"},
		{Name: "isolated", Model: "carbon", QuotaScope: "different"},
		{Name: "unknown", QuotaScope: "shared"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.models.LauncherLists.Seed(launcherlist.KeyOf("server", ""), raw, now, s.DeviceConnectedAt("server"))
	s.CacheLauncherModelRows(ctx, "server", "catalog", []proto.AgentModel{
		{ID: "short", Resolved: "carbon", Aliases: []string{"fast"}, Default: true}, {ID: "neon"},
	})
	until, active := s.RecordModelCapacityCooldownAt(ctx, "server", "peer", "shared", "carbon", "other", "503", now, now)
	if !active {
		t.Fatal("could not seed cooldown")
	}
	for _, tc := range []struct {
		launcher, model string
		blocked         bool
	}{
		{"catalog", "", true}, {"managed", "", true}, {"listed", "", true}, {"snapshot", "", true},
		{"catalog", "fast", true}, {"catalog", "neon", false}, {"catalog", "  ", true},
		{"isolated", "", false}, {"unknown", "", false}, {"unknown", "carbon", true},
	} {
		target := ConversationExecution{Machine: "server", Launcher: tc.launcher, Model: tc.model}
		err := s.CheckLimitFallbackTarget(ctx, target, now)
		if (err != nil) != tc.blocked || err != nil && err.Error() != "capacity_cooldown until "+until.Format(time.RFC3339) {
			t.Errorf("target %+v: got %v, want blocked=%v", target, err, tc.blocked)
		}
	}
	if why := s.LimitFallbackLauncherHealth(ctx, "server", "catalog"); why != "" {
		t.Fatalf("new chat refused before model resolution: %s", why)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		switch call.Method {
		case assistantwire.DeviceLaunchersList, assistantwire.DeviceLaunchersModels, assistantwire.DeviceLaunchersCheck:
			t.Errorf("unexpected live lookup: %s", call.Method)
		}
	}
}

func TestLimitFallbackTargetPriorityAndDeadlineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, _, store := modelService(t)
		source := rapid.SampledFrom([]string{"carbon", "neon"}).Draw(rt, "source")
		choices := rapid.SampledFrom([]string{"", "carbon", "neon"})
		explicit, defaultModel := choices.Draw(rt, "explicit"), choices.Draw(rt, "default")
		scope := rapid.SampledFrom([]string{"", "shared", "other"}).Draw(rt, "scope")
		if err := store.PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{"server": {
			{Name: "backup", Model: defaultModel, QuotaScope: "shared"},
			{Name: "peer", Model: defaultModel, QuotaScope: "shared"},
		}}); err != nil {
			rt.Fatal(err)
		}
		at := time.Now().UTC()
		until, ok := s.RecordModelCapacityCooldownAt(ctx, "server", "backup", scope, source, "other", "503", at, at)
		if !ok {
			rt.Fatal("missing cooldown")
		}
		offset := rapid.SampledFrom([]time.Duration{-time.Nanosecond, 0, time.Nanosecond}).Draw(rt, "offset")
		now := until.Add(offset)
		order := rapid.Permutation([]ConversationExecution{
			{Machine: "server", Launcher: "backup", Model: explicit, PermissionMode: "plan"},
			{Machine: "server", Launcher: "peer", Model: explicit},
			{Machine: "server", Launcher: "backup"},
			{Machine: "other", Launcher: "backup", Model: source},
		}).Draw(rt, "order")
		original := slices.Clone(order)
		before := s.ActiveModelCapacityCooldowns(ctx, "", "", at)
		for _, target := range order {
			model := target.Model
			if model == "" {
				model = defaultModel
			}
			matches := scope == "shared" || scope == "" && target.Launcher == "backup"
			want := target.Machine == "server" && matches && model == source && offset < 0
			if err := s.CheckLimitFallbackTarget(ctx, target, now); (err != nil) != want {
				rt.Fatalf("target %+v default=%q cooled=%q scope=%q offset=%v: got %v, want blocked=%v",
					target, defaultModel, source, scope, offset, err, want)
			}
		}
		if !slices.Equal(original, order) || !slices.Equal(before, s.ActiveModelCapacityCooldowns(ctx, "", "", at)) {
			rt.Fatal("admission changed the requested execution or cooldown evidence")
		}
	})
}

func TestCapacityCooldownDeduplicatesMultipleSessionsWithoutPingPongEscalation(t *testing.T) {
	ctx := context.Background()
	comp := New(newHealthCleanupHost(t))
	t0 := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	const errText = "HTTP 503: No capacity available for model gemini-4-neon-high"

	u1, ok1 := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, t0, t0.Add(time.Second))
	if !ok1 || !u1.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("s1 first failure = (%v, %v), want (%v, true)", u1, ok1, t0.Add(30*time.Second))
	}

	t1 := t0.Add(time.Second)
	u2, ok2 := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s2", errText, t1, t1)
	wantUntil := t1.Add(60 * time.Second)
	if !ok2 || !u2.Equal(wantUntil) {
		t.Fatalf("s2 second failure = (%v, %v), want (%v, true)", u2, ok2, wantUntil)
	}

	// Polling both failed sessions repeatedly must not ping-pong escalate Failures or refresh RecordedAt.
	for i := 1; i <= 5; i++ {
		pollAt := t0.Add(time.Duration(i*5) * time.Second)
		got1, active1 := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, t0, pollAt)
		if !active1 || !got1.Equal(wantUntil) {
			t.Fatalf("poll %d s1 = (%v, %v), want (%v, true)", i, got1, active1, wantUntil)
		}
		got2, active2 := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s2", errText, t1, pollAt)
		if !active2 || !got2.Equal(wantUntil) {
			t.Fatalf("poll %d s2 = (%v, %v), want (%v, true)", i, got2, active2, wantUntil)
		}
	}

	key := capacityCooldownKey{Machine: "l4", Launcher: "agy", Model: "gemini-4-neon-high"}
	comp.health.Mu.Lock()
	entry := comp.health.CapacityCooldowns[key]
	comp.health.Mu.Unlock()
	if entry.Failures != 2 {
		t.Fatalf("entry.Failures = %d, want 2", entry.Failures)
	}
	if !entry.RecordedAt.Equal(t1) {
		t.Fatalf("entry.RecordedAt = %v, want %v (must not be refreshed by duplicate polls)", entry.RecordedAt, t1)
	}

	// After the 60s cooldown expires, stale snapshots of s1 and s2 must not re-open it.
	afterExpiry := t0.Add(70 * time.Second)
	if u, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, t0, afterExpiry); active {
		t.Fatalf("stale s1 after expiry re-opened cooldown: until=%v", u)
	}
	if u, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s2", errText, t1, afterExpiry); active {
		t.Fatalf("stale s2 after expiry re-opened cooldown: until=%v", u)
	}

	// A genuinely new failed turn on s1 within the streak window escalates cleanly to Failures=3 (2m).
	tNew := t0.Add(75 * time.Second)
	u3, ok3 := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, tNew, tNew)
	if !ok3 || !u3.Equal(tNew.Add(2*time.Minute)) {
		t.Fatalf("new failure on s1 = (%v, %v), want (%v, true)", u3, ok3, tNew.Add(2*time.Minute))
	}
}

func TestCapacityCooldownClearTombstonePreventsStaleSessionReRecording(t *testing.T) {
	ctx := context.Background()
	comp := New(newHealthCleanupHost(t))
	t0 := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	const errText = "HTTP 503: No capacity available for model gemini-4-neon-high"

	comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", "s1", errText, t0, t0)
	comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", "s2", errText, t0.Add(time.Second), t0.Add(time.Second))

	// A newer clean reply clears the cooldown at t0+5s.
	clearAt := t0.Add(5 * time.Second)
	comp.ClearModelCapacityCooldown(ctx, "l4", "agy-alias", "acct-1", "gemini-4-neon-high", clearAt)

	if _, cooling := comp.ModelCapacityCooldown(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", t0.Add(6*time.Second)); cooling {
		t.Fatal("cooldown still active after ClearModelCapacityCooldown")
	}

	// Re-observing older failed sessions (<= clearAt) on the next snapshot must not re-create the cooldown.
	pollAt := t0.Add(7 * time.Second)
	for _, tc := range []struct {
		sid    string
		turnAt time.Time
	}{
		{"s1", t0},
		{"s2", t0.Add(time.Second)},
		{"", clearAt},
	} {
		if u, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", tc.sid, errText, tc.turnAt, pollAt); active {
			t.Fatalf("stale session %q at %v re-created cleared cooldown: until=%v", tc.sid, tc.turnAt, u)
		}
	}
	if _, cooling := comp.ModelCapacityCooldown(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", pollAt); cooling {
		t.Fatal("cleared cooldown was re-opened by stale sessions")
	}

	// A genuinely newer failure (> clearAt) starts fresh at Failures=1 (30s).
	tNew := t0.Add(10 * time.Second)
	uNew, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", "s3", errText, tNew, tNew)
	if !active || !uNew.Equal(tNew.Add(30*time.Second)) {
		t.Fatalf("fresh failure after clear = (%v, %v), want (%v, true)", uNew, active, tNew.Add(30*time.Second))
	}
	// Re-observing pre-clear s1 after s3's fresh failure must not escalate s3 to Failures=2.
	if uStale, activeStale := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", "s1", errText, t0, t0.Add(11*time.Second)); !activeStale || !uStale.Equal(uNew) {
		t.Fatalf("pre-clear s1 escalated s3's fresh cooldown: got (%v, %v), want (%v, true)", uStale, activeStale, uNew)
	}

	// Unconditional clear (zero timestamp) removes the entry with no tombstone.
	comp.ClearModelCapacityCooldown(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", time.Time{})
	uAfterZeroClear, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "acct-1", "gemini-4-neon-high", "s1", errText, t0, t0.Add(12*time.Second))
	if !active || !uAfterZeroClear.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("record after zero clear = (%v, %v), want (%v, true)", uAfterZeroClear, active, t0.Add(30*time.Second))
	}
}

func TestCapacityCooldownOutOfOrderTurnsKeepMonotonicUntilAndLastTurnAt(t *testing.T) {
	ctx := context.Background()
	comp := New(newHealthCleanupHost(t))
	t0 := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	const errText = "HTTP 503: No capacity available for model gemini-4-neon-high"

	// Escalate to 5m max with latest failure at t0+20s.
	for i := range 5 {
		ts := t0.Add(time.Duration(i*5) * time.Second) // t0, t0+5, t0+10, t0+15, t0+20
		comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "newer", errText, ts, ts)
	}
	wantUntil := t0.Add(20*time.Second + 5*time.Minute)

	// Observing a different session that failed earlier (t0+5s) must not shrink Until or regress LastTurnAt.
	now := t0.Add(25 * time.Second)
	gotUntil, active := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "older", errText, t0.Add(5*time.Second), now)
	if !active || !gotUntil.Equal(wantUntil) {
		t.Fatalf("out-of-order earlier failure shrunk Until: got (%v, %v), want (%v, true)", gotUntil, active, wantUntil)
	}

	// A clean reply at t0+10s (< latest failure t0+20s) must NOT clear the active cooldown.
	comp.ClearModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", t0.Add(10*time.Second))
	if u, cooling := comp.ModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", now); !cooling || !u.Equal(wantUntil) {
		t.Fatalf("clean reply older than latest failure cleared cooldown: got (%v, %v), want (%v, true)", u, cooling, wantUntil)
	}

	// An already-expired historical failure must return the existing active cooldown without disturbing it.
	key := capacityCooldownKey{Machine: "l4", Launcher: "agy", Model: "gemini-4-neon-high"}
	comp.health.Mu.Lock()
	failuresBefore := comp.health.CapacityCooldowns[key].Failures
	comp.health.Mu.Unlock()

	gotOld, activeOld := comp.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "ancient", errText, t0.Add(-10*time.Minute), now)
	if !activeOld || !gotOld.Equal(wantUntil) {
		t.Fatalf("expired historical failure disturbed active cooldown: got (%v, %v), want (%v, true)", gotOld, activeOld, wantUntil)
	}
	comp.health.Mu.Lock()
	failuresAfter := comp.health.CapacityCooldowns[key].Failures
	comp.health.Mu.Unlock()
	if failuresAfter != failuresBefore {
		t.Fatalf("expired historical failure escalated Failures from %d to %d", failuresBefore, failuresAfter)
	}
}

func TestShortCooldownClassificationPreservesIsCapacityUnavailableSemantics(t *testing.T) {
	noAccSess := proto.Session{
		TurnError:     `API Error: 503 no eligible upstream account is currently available {"secret":"sk-leak-999"}`,
		TurnErrorKind: proto.TurnErrorTransient,
		TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
	}
	if IsCapacityUnavailableSession(noAccSess, noAccSess.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must stay false for 503 no_account")
	}
	kind, detail, ok := shortCooldownSessionFailure(noAccSess, noAccSess.TurnError)
	if !ok || kind != assistantwire.LauncherErrorUpstream || detail != "503 no_account: no eligible upstream account" || strings.Contains(detail, "sk-leak-999") {
		t.Fatalf("shortCooldownSessionFailure(503 no_account) = (%q, %q, %v)", kind, detail, ok)
	}

	wrapped429NoAcc := proto.Session{
		TurnError:     `API Error: Request rejected (429): no eligible upstream account {"token":"secret-xyz"}`,
		TurnErrorCode: proto.TurnErrorRateLimited,
	}
	if IsCapacityUnavailableSession(wrapped429NoAcc, wrapped429NoAcc.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must stay false for 429-wrapped no_account")
	}
	if kind, detail, ok := shortCooldownSessionFailure(wrapped429NoAcc, wrapped429NoAcc.TurnError); !ok || kind != assistantwire.LauncherErrorUpstream || detail != "503 no_account: no eligible upstream account" || strings.Contains(detail, "secret-xyz") {
		t.Fatalf("shortCooldownSessionFailure(429-wrapped no_account) = (%q, %q, %v)", kind, detail, ok)
	}

	overloadedSess := proto.Session{
		TurnError:     `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded sk-secret"}}`,
		TurnErrorKind: proto.TurnErrorTransient,
	}
	if IsCapacityUnavailableSession(overloadedSess, overloadedSess.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must stay false for 529 overloaded")
	}
	if kind, detail, ok := shortCooldownSessionFailure(overloadedSess, overloadedSess.TurnError); !ok || kind != "" || detail != "529 overloaded: upstream model service overloaded" || strings.Contains(detail, "sk-secret") {
		t.Fatalf("shortCooldownSessionFailure(529 overloaded) = (%q, %q, %v)", kind, detail, ok)
	}

	agyCapSess := proto.Session{
		TurnError:     `HTTP 503: No capacity available for model gemini-4-neon-high {"token":"sk-cap-secret"}`,
		TurnErrorKind: proto.TurnErrorTransient,
		TurnErrorCode: proto.TurnErrorCapacityUnavailable,
	}
	if !IsCapacityUnavailableSession(agyCapSess, agyCapSess.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must remain true for AGY 503 No capacity")
	}
	if kind, detail, ok := shortCooldownSessionFailure(agyCapSess, agyCapSess.TurnError); !ok || kind != "" || detail != "503 capacity_unavailable: No capacity available" || strings.Contains(detail, "sk-cap-secret") {
		t.Fatalf("shortCooldownSessionFailure(AGY capacity) = (%q, %q, %v)", kind, detail, ok)
	}

	// Cut-off LastText fallback when errText and TurnError are both empty.
	cutOffNoAcc := proto.Session{
		LastText: "API Error: 503 no eligible upstream account is currently available",
	}
	if kind, detail, ok := shortCooldownSessionFailure(cutOffNoAcc, ""); !ok || kind != assistantwire.LauncherErrorUpstream || detail != "503 no_account: no eligible upstream account" {
		t.Fatalf("shortCooldownSessionFailure(cut-off LastText) = (%q, %q, %v)", kind, detail, ok)
	}

	for _, tc := range []struct {
		name string
		sess proto.Session
	}{
		{"plain_429", proto.Session{TurnError: "API Error: 429 Too Many Requests", TurnErrorCode: proto.TurnErrorRateLimited}},
		{"auth_401", proto.Session{TurnError: "API Error: 401 unauthorized", TurnErrorKind: proto.TurnErrorUser}},
		{"auth_401_quoting_no_account", proto.Session{TurnError: "API Error: 401 unauthorized: no_account"}},
		{"forbidden_403_quoting_no_account", proto.Session{TurnError: "API Error: 403 forbidden: no eligible upstream account"}},
		{"usage_limit", proto.Session{TurnError: "You've hit your session limit · resets 5pm (UTC)", TurnErrorKind: proto.TurnErrorUsageLimit}},
		{"usage_limit_quoting_no_account", proto.Session{TurnError: "API Error: 503 no eligible upstream account", TurnErrorKind: proto.TurnErrorUsageLimit}},
		{"runtime_step_desync", proto.Session{TurnError: "API Error: 503 no_account", TurnErrorKind: proto.TurnErrorTransient, TurnErrorCode: proto.TurnErrorRuntimeStepDesync}},
		{"stopped", proto.Session{TurnError: "API Error: 503 no_account", TurnErrorKind: proto.TurnErrorStopped}},
		{"no_output_silent", proto.Session{TurnError: "API Error: 503 no_account", TurnErrorKind: proto.TurnErrorNoOutput}},
	} {
		if _, _, ok := shortCooldownSessionFailure(tc.sess, tc.sess.TurnError); ok {
			t.Fatalf("shortCooldownSessionFailure(%s) = true, want false", tc.name)
		}
	}
}

func TestCapacityCooldownColdCatalogAliasMatchingDedupAndSnapshot(t *testing.T) {
	ctx := context.Background()
	comp := New(newHealthCleanupHost(t))
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Synthetic placeholder models must never record a cooldown.
	if u, ok := comp.RecordModelCapacityCooldownAt(ctx, "box-a", "gateway-a", "", "<synthetic>", "s0", "503 no_account", t0, t0); ok || !u.IsZero() {
		t.Fatalf("synthetic placeholder recorded cooldown: (%v, %v)", u, ok)
	}

	// Record prefixed model with zero catalog cache; bare and [1m] variants must all match.
	u1, ok1 := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-a", "gateway-a", "", "vendor/claude-opus-5-5", "s1", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)
	if !ok1 || !u1.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("first record = (%v, %v), want (%v, true)", u1, ok1, t0.Add(30*time.Second))
	}
	// Dual-path re-observation of the same session under bare alias spelling must deduplicate to Failures == 1.
	uDup, okDup := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-a", "gateway-a", "", "claude-opus-5-5", "s1", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0.Add(time.Second))
	if !okDup || !uDup.Equal(u1) {
		t.Fatalf("alias duplicate escalated cooldown: got (%v, %v), want (%v, true)", uDup, okDup, u1)
	}
	// Zero-turnAt duplicate for same sessionID must also deduplicate without escalating Failures.
	uZero1, okZ1 := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-b", "claude", "", "claude-opus-5-5", "s-zero", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", time.Time{}, t0)
	uZero2, okZ2 := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-b", "claude", "", "claude-opus-5-5", "s-zero", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", time.Time{}, t0.Add(2*time.Second))
	if !okZ1 || !okZ2 || !uZero1.Equal(uZero2) {
		t.Fatalf("zero-turnAt duplicate escalated cooldown: first=(%v,%v) second=(%v,%v)", uZero1, okZ1, uZero2, okZ2)
	}

	for _, alias := range []string{"vendor/claude-opus-5-5", "claude-opus-5-5", "claude-opus-5-5[1m]", "vendor/claude-opus-5-5[1m]"} {
		if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", alias, t0.Add(5*time.Second)); !cooling {
			t.Fatalf("ModelCapacityCooldown(%q) = false, want true", alias)
		}
	}
	for _, unrelated := range []string{"vendor/claude-sonnet-5-5", "claude-sonnet-5-5", "", "<synthetic>"} {
		if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", unrelated, t0.Add(5*time.Second)); cooling {
			t.Fatalf("ModelCapacityCooldown(%q) = true, want false (must isolate sibling/empty models)", unrelated)
		}
	}

	// ActiveModelCapacityCooldowns returns deterministically sorted snapshots and filters cleanly.
	all := comp.ActiveModelCapacityCooldowns(ctx, "", "", t0.Add(5*time.Second))
	if len(all) != 2 {
		t.Fatalf("ActiveModelCapacityCooldowns = %+v, want 2 entries", all)
	}
	if all[0].Machine != "box-a" || all[0].Launcher != "gateway-a" || all[0].Model != "vendor/claude-opus-5-5" ||
		all[0].Kind != assistantwire.LauncherErrorUpstream || all[0].Failures != 1 || all[0].Detail != "503 no_account: no eligible upstream account" {
		t.Fatalf("unexpected first snapshot entry: %+v", all[0])
	}
	if all[1].Machine != "box-b" || all[1].Launcher != "claude" || all[1].Failures != 1 {
		t.Fatalf("unexpected second snapshot entry: %+v", all[1])
	}
	if native := comp.ActiveModelCapacityCooldowns(ctx, "", "native:claude", t0.Add(5*time.Second)); len(native) != 1 || native[0].Machine != "box-b" {
		t.Fatalf("native channel filter = %+v, want box-b claude only", native)
	}
	// Cross-channel-kind negatives: shell:claude must NOT match native claude, native:gateway-a must NOT match shell gateway-a.
	if wrong := comp.ActiveModelCapacityCooldowns(ctx, "", "shell:claude", t0.Add(5*time.Second)); len(wrong) != 0 {
		t.Fatalf("shell:claude falsely matched native claude: %+v", wrong)
	}
	if wrong := comp.ActiveModelCapacityCooldowns(ctx, "", "native:gateway-a", t0.Add(5*time.Second)); len(wrong) != 0 {
		t.Fatalf("native:gateway-a falsely matched non-native gateway-a: %+v", wrong)
	}
	if shell := comp.ActiveModelCapacityCooldowns(ctx, "", "shell:gateway-a", t0.Add(5*time.Second)); len(shell) != 1 || shell[0].Launcher != "gateway-a" {
		t.Fatalf("shell:gateway-a channel filter = %+v, want gateway-a", shell)
	}
	if expired := comp.ActiveModelCapacityCooldowns(ctx, "", "", t0.Add(time.Minute)); expired != nil {
		t.Fatalf("expected nil after expiry, got %+v", expired)
	}

	// Cross-spelling + cross-scope escalation reuses the single canonical entry and escalates Failures 1 -> 2 (60s).
	uEsc, okEsc := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-a", "gateway-a", "scope-gw-a", "claude-opus-5-5", "s2", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0.Add(2*time.Second), t0.Add(2*time.Second))
	if !okEsc || !uEsc.Equal(t0.Add(2*time.Second+60*time.Second)) {
		t.Fatalf("cross-spelling/scope escalation = (%v, %v), want (%v, true)", uEsc, okEsc, t0.Add(62*time.Second))
	}
	if snap := comp.ActiveModelCapacityCooldowns(ctx, "box-a", "gateway-a", t0.Add(5*time.Second)); len(snap) != 1 || snap[0].Failures != 2 || snap[0].Scope != "scope-gw-a" {
		t.Fatalf("expected single unified upgraded entry with Failures=2 Scope=scope-gw-a, got %+v", snap)
	}

	// Clearing via bare [1m] alias clears prefixed entry and tombstones stale replays under either spelling.
	clearAt := t0.Add(6 * time.Second)
	comp.ClearModelCapacityCooldown(ctx, "box-a", "gateway-a", "scope-gw-a", "claude-opus-5-5[1m]", clearAt)
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "scope-gw-a", "vendor/claude-opus-5-5", t0.Add(7*time.Second)); cooling {
		t.Fatal("alias clear failed to clear prefixed cooldown")
	}
	for _, replayModel := range []string{"vendor/claude-opus-5-5", "claude-opus-5-5"} {
		if u, active := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-a", "gateway-a", "scope-gw-a", replayModel, "s-stale", assistantwire.LauncherErrorUpstream, "503 no_account", t0, t0.Add(8*time.Second)); active {
			t.Fatalf("stale replay (%q) bypassed alias tombstone: until=%v", replayModel, u)
		}
	}

	// Zero-UpdatedAt failed session must NOT resurrect cooldown after ClearModelCapacityCooldown!
	comp.ClearModelCapacityCooldown(ctx, "box-b", "claude", "", "claude-opus-5-5", t0.Add(5*time.Second))
	if u, active := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-b", "claude", "", "claude-opus-5-5", "s-zero", assistantwire.LauncherErrorUpstream, "503 no_account", time.Time{}, t0.Add(6*time.Second)); active {
		t.Fatalf("stale zero-UpdatedAt session s-zero resurrected cleared cooldown: until=%v", u)
	}
	// A genuinely newer timestamped turn on s-zero (> clearAt) records fresh at Failures == 1.
	if u, active := comp.recordModelCapacityCooldownAtWithKind(ctx, "box-b", "claude", "", "claude-opus-5-5", "s-zero", assistantwire.LauncherErrorUpstream, "503 no_account", t0.Add(10*time.Second), t0.Add(10*time.Second)); !active || !u.Equal(t0.Add(40*time.Second)) {
		t.Fatalf("fresh turn on s-zero after clear = (%v, %v), want (%v, true)", u, active, t0.Add(40*time.Second))
	}
}

func TestCapacityCooldownCatalogAliasUnifiedEntryAndZeroUpdatedAtSuccessTombstone(t *testing.T) {
	ctx := context.Background()
	s, f := launcherHealthHubL2(t)
	useHostL2(s, f)
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "gateway-a", Agent: "claude"})
	f.agentModels = map[string][]proto.AgentModel{
		"gateway-a": {
			{ID: "opus", Resolved: "claude-opus-5-5", Aliases: []string{"vendor/claude-opus-5-5"}},
		},
	}
	// Populate launcher model cache once via LauncherModelRows + cacheLauncherModelRows.
	rows, err := s.LauncherModelRows(ctx, "l4", "gateway-a", false)
	if err != nil || len(rows.Models) == 0 {
		t.Fatalf("LauncherModelRows: err=%v rows=%+v", err, rows.Models)
	}
	s.cacheLauncherModelRows(ctx, "l4", "gateway-a", rows.Models, time.Now())
	t0 := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	// Failure 1 under catalog alias "opus", failure 2 under resolved "claude-opus-5-5" -> single unified entry with Failures=2 (60s).
	u1, ok1 := s.recordModelCapacityCooldownAtWithKind(ctx, "l4", "gateway-a", "", "opus", "s1", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)
	if !ok1 || !u1.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("first catalog alias failure = (%v, %v)", u1, ok1)
	}
	u2, ok2 := s.recordModelCapacityCooldownAtWithKind(ctx, "l4", "gateway-a", "", "claude-opus-5-5", "s2", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0.Add(time.Second), t0.Add(time.Second))
	if !ok2 || !u2.Equal(t0.Add(61*time.Second)) {
		t.Fatalf("second catalog alias failure = (%v, %v), want (%v, true)", u2, ok2, t0.Add(61*time.Second))
	}
	if snap := s.ActiveModelCapacityCooldowns(ctx, "l4", "gateway-a", t0.Add(2*time.Second)); len(snap) != 1 || snap[0].Failures != 2 {
		t.Fatalf("expected single unified catalog-alias entry with Failures=2, got %+v", snap)
	}

	// Zero-UpdatedAt clean reply in ObserveSessionTurn uses now as tombstone timestamp so stale failure under catalog alias cannot re-open cooldown.
	reqAlias := "vendor/claude-opus-5-5"
	s.ObserveSessionTurn(ctx, "l4", proto.Session{
		SessionID:      "s-zero-ok",
		Launcher:       "gateway-a",
		Model:          "",
		RequestedModel: &reqAlias,
		Status:         proto.StatusDone,
		LastText:       "Done",
	}, "", assistantwire.TriageConfig{}, t0.Add(5*time.Second))
	if _, cooling := s.ModelCapacityCooldown(ctx, "l4", "gateway-a", "", "opus", t0.Add(6*time.Second)); cooling {
		t.Fatal("zero-UpdatedAt clean turn did not clear catalog-alias cooldown")
	}
	// Stale pre-clear failure under resolved spelling must be blocked by catalog-alias tombstone.
	if u, active := s.recordModelCapacityCooldownAtWithKind(ctx, "l4", "gateway-a", "", "claude-opus-5-5", "s3-stale", assistantwire.LauncherErrorUpstream, "503 no_account", t0.Add(3*time.Second), t0.Add(7*time.Second)); active {
		t.Fatalf("stale resolved-model failure bypassed catalog-alias tombstone: until=%v", u)
	}
}

func TestObserveSessionTurnRequestedModelNoAccountOverloadedAndClear(t *testing.T) {
	ctx := context.Background()
	comp, _ := launcherHealthHubL2(t)
	t0 := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	reqOpus := "vendor/claude-opus-5-5"
	reqSonnet := "vendor/claude-sonnet-5-5"

	turn1NoAcc := proto.Session{
		SessionID:      "s-t1-503",
		Launcher:       "gateway-a",
		Model:          "",
		RequestedModel: &reqOpus,
		Status:         proto.StatusDone,
		TurnError:      "API Error: 503 no eligible upstream account is currently available",
		TurnErrorKind:  proto.TurnErrorTransient,
		TurnErrorCode:  proto.TurnErrorUpstreamUnavailable,
		UpdatedAt:      t0,
	}
	if out := SessionTurnOutcomeOf(&turn1NoAcc); out.model != "vendor/claude-opus-5-5" {
		t.Fatalf("SessionTurnOutcomeOf.model = %q, want vendor/claude-opus-5-5", out.model)
	}
	comp.ObserveFleetSessionTurn(ctx, "box-a", turn1NoAcc, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0.Add(time.Second))
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "claude-opus-5-5", t0.Add(2*time.Second)); !cooling {
		t.Fatal("Turn 1 503 no_account with RequestedModel only failed to arm cooldown")
	}
	if _, bad := comp.LauncherUnusable(ctx, "box-a", "gateway-a"); bad {
		t.Fatal("general ObserveFleetSessionTurn must never poison LauncherHealth")
	}

	// Non-inbox 529 overloaded with <synthetic> Model and real RequestedModel arms per-model cooldown.
	turn1Overload := proto.Session{
		SessionID:      "s-t1-529",
		Launcher:       "gateway-a",
		Model:          "<synthetic>",
		RequestedModel: &reqSonnet,
		Status:         proto.StatusDone,
		TurnError:      `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		TurnErrorKind:  proto.TurnErrorTransient,
		UpdatedAt:      t0,
	}
	comp.ObserveFleetSessionTurn(ctx, "box-a", turn1Overload, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0.Add(time.Second))
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "vendor/claude-sonnet-5-5", t0.Add(2*time.Second)); !cooling {
		t.Fatal("Turn 1 529 overloaded with <synthetic>+RequestedModel failed to arm cooldown")
	}

	// Successful reply with RequestedModel only clears opus cooldown and prevents stale replay.
	cleanReqOnly := proto.Session{
		SessionID:      "s-t1-ok",
		Launcher:       "gateway-a",
		Model:          "",
		RequestedModel: &reqOpus,
		Status:         proto.StatusDone,
		LastText:       "Completed cleanly",
		UpdatedAt:      t0.Add(5 * time.Second),
	}
	comp.ObserveSessionTurn(ctx, "box-a", cleanReqOnly, "", assistantwire.TriageConfig{}, t0.Add(6*time.Second))
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "vendor/claude-opus-5-5", t0.Add(7*time.Second)); cooling {
		t.Fatal("clean RequestedModel-only turn did not clear cooldown")
	}
	// Sibling sonnet cooldown stays active.
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "vendor/claude-sonnet-5-5", t0.Add(7*time.Second)); !cooling {
		t.Fatal("clearing opus disturbed sibling sonnet cooldown")
	}
	// Re-observing stale turn1NoAcc must not re-open opus cooldown.
	comp.ObserveSessionTurn(ctx, "box-a", turn1NoAcc, turn1NoAcc.TurnError, assistantwire.TriageConfig{}, t0.Add(8*time.Second))
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "vendor/claude-opus-5-5", t0.Add(8*time.Second)); cooling {
		t.Fatal("stale 503 re-opened cleared cooldown after RequestedModel-only recovery")
	}

	// Clean reply where Model and RequestedModel differ clears cooldowns on BOTH spellings.
	aliasReq := "alias-sonnet-custom"
	comp.RecordModelCapacityCooldownAt(ctx, "box-a", "gateway-a", "", aliasReq, "s-alias", "529 overloaded", t0.Add(9*time.Second), t0.Add(9*time.Second))
	cleanDual := proto.Session{
		SessionID:      "s-dual-ok",
		Launcher:       "gateway-a",
		Model:          "vendor/claude-sonnet-5-5",
		RequestedModel: &aliasReq,
		Status:         proto.StatusDone,
		LastText:       "Done",
		UpdatedAt:      t0.Add(10 * time.Second),
	}
	comp.ObserveSessionTurn(ctx, "box-a", cleanDual, "", assistantwire.TriageConfig{}, t0.Add(11*time.Second))
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", "vendor/claude-sonnet-5-5", t0.Add(11*time.Second)); cooling {
		t.Fatal("clean dual-model turn did not clear Model cooldown")
	}
	if _, cooling := comp.ModelCapacityCooldown(ctx, "box-a", "gateway-a", "", aliasReq, t0.Add(11*time.Second)); cooling {
		t.Fatal("clean dual-model turn did not clear distinct RequestedModel cooldown")
	}
}
