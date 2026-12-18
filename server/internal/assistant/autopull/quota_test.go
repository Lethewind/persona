package autopull

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaStrPtr(s string) *string { return &s }

func TestQuotaSnapshotModelIsolationAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	reset := base.Add(2 * time.Hour)
	canon := func(m string) string { return strings.TrimPrefix(m, "alias-") }

	// 1. Deprecated single-model stale 429 (including <synthetic> + RequestedModel) must NOT lock sibling model.
	t.Run("deprecated_model_does_not_lock_sibling", func(t *testing.T) {
		snap := NewQuotaSnapshot(base, canon)
		snap.AddSession("alias-m1", proto.Session{
			SessionID:         "s1",
			Launcher:          "relay",
			Agent:             "claude",
			Model:             "<synthetic>",
			RequestedModel:    quotaStrPtr("provider/deprecated-model"),
			Status:            proto.StatusIdle,
			UpdatedAt:         base.Add(-5 * time.Minute),
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnError:         "API Error: Request rejected (429) · model quota exceeded · secret-token-do-not-leak",
			TurnErrorResetsAt: &reset,
		}, "ch-relay", true)

		healthy := NewQuotaTarget("m1", "relay", "ch-relay", "", "provider/healthy-model", nil, true)
		if blocked, detail := snap.Check(healthy); blocked || detail != nil {
			t.Fatalf("healthy sibling blocked: blocked=%v detail=%+v", blocked, detail)
		}

		// Archived, deleted, working, and unattributed multi-model sessions are ignored.
		del := proto.Session{
			SessionID: "s-del", Launcher: "relay", Agent: "claude", Model: "provider/healthy-model",
			Status: proto.StatusIdle, UpdatedAt: base, TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnError: "429", TurnErrorResetsAt: &reset,
		}
		del.SetDeleted(true)
		snap.AddSession("m1", del, "ch-relay", true)
		snap.AddSession("m1", proto.Session{
			SessionID: "s-arch", Launcher: "relay", Agent: "claude", Model: "provider/healthy-model",
			Archived: true, Status: proto.StatusIdle, UpdatedAt: base, TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnError: "429", TurnErrorResetsAt: &reset,
		}, "ch-relay", true)
		snap.AddSession("m1", proto.Session{
			SessionID: "s-unattr", Launcher: "relay", Agent: "claude", Model: "<synthetic>",
			Status: proto.StatusIdle, UpdatedAt: base, TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnError: "429", TurnErrorResetsAt: &reset,
		}, "ch-relay", true)
		snap.AddAccountLimit("m1", "relay", "", "ch-relay", "claude:abc", "", "429 legacy", true, reset, base, false)
		snap.AddHealth("m1", "relay", "ch-relay", proto.ChannelManaged, "claude", "failing", "usage_limit", "", "claude:abc", "429 legacy", nil, &reset, nil, base, true)

		if blocked, detail := snap.Check(healthy); blocked || detail != nil {
			t.Fatalf("archived/deleted/unattributed limits blocked healthy model: %v %+v", blocked, detail)
		}

		// 2. Active in-use model matches case, [1m], vendor/ prefix, and alias, returning secret-free detail.
		for _, tc := range []struct {
			model   string
			aliases []string
		}{
			{"provider/deprecated-model", nil},
			{"PROVIDER/DEPRECATED-MODEL", nil},
			{"provider/deprecated-model[1m]", nil},
			{"deprecated-model", nil},
			{"opus", []string{"provider/deprecated-model"}},
		} {
			target := NewQuotaTarget("m1", "relay", "ch-relay", "", tc.model, tc.aliases, true)
			blocked, detail := snap.Check(target)
			if !blocked || detail == nil {
				t.Fatalf("target %q (aliases=%v) expected blocked", tc.model, tc.aliases)
			}
			if detail.Launcher != "relay" || detail.Model != "provider/deprecated-model" || !detail.ResetAt.Equal(reset) {
				t.Fatalf("unexpected detail: %+v", detail)
			}
		}
	})

	// 3. Expired ResetAt <= now auto-unblocks deterministically.
	t.Run("expired_reset_auto_unblocks", func(t *testing.T) {
		snap := NewQuotaSnapshot(reset, canon)
		snap.AddSession("m1", proto.Session{
			SessionID: "s1", Launcher: "relay", Agent: "claude", Model: "provider/deprecated-model",
			Status: proto.StatusIdle, UpdatedAt: base, TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnError: "429", TurnErrorResetsAt: &reset,
		}, "ch-relay", true)
		snap.AddAccountLimit("m1", "relay", "", "ch-relay", "claude:abc", "provider/deprecated-model", "429", true, reset, base, false)
		snap.AddHealth("m1", "relay", "ch-relay", proto.ChannelManaged, "claude", "failing", "usage_limit", "provider/deprecated-model", "claude:abc", "429", nil, &reset, nil, base, true)
		if !snap.Empty() {
			t.Fatalf("expected expired limits to be dropped at reset == now, got %d entries", len(snap.entries))
		}
	})

	// 4. CheckCandidates unblocks immediately when a healthy fallback exists; otherwise returns earliest reset.
	t.Run("check_candidates_fallback_and_earliest_reset", func(t *testing.T) {
		later := base.Add(4 * time.Hour)
		snap := NewQuotaSnapshot(base, canon)
		snap.AddAccountLimit("m1", "relay", "", "ch-relay", "claude:a", "model-a", "429", true, later, base, false)
		snap.AddAccountLimit("m1", "relay", "", "ch-relay", "claude:a", "model-b", "429", true, reset, base, false)

		candA := NewQuotaTarget("m1", "relay", "ch-relay", "claude:a", "model-a", nil, true)
		candB := NewQuotaTarget("m1", "relay", "ch-relay", "claude:a", "model-b", nil, true)
		candC := NewQuotaTarget("m1", "relay", "ch-relay", "claude:a", "model-c", nil, true)

		if blocked, detail := snap.CheckCandidates([]QuotaTarget{candA, candC}); blocked || detail != nil {
			t.Fatalf("expected unblocked when fallback candC is healthy: %v %+v", blocked, detail)
		}
		blocked, detail := snap.CheckCandidates([]QuotaTarget{candA, candB})
		if !blocked || detail == nil || detail.Model != "model-b" || !detail.ResetAt.Equal(reset) {
			t.Fatalf("expected earliest recovering candidate model-b @ %v, got blocked=%v detail=%+v", reset, blocked, detail)
		}
	})

	// 5. Native single-account CLI isolation and AGY / agy@profile isolation.
	t.Run("native_and_agy_profile_isolation", func(t *testing.T) {
		snap := NewQuotaSnapshot(base, canon)
		nativeSess := proto.Session{
			SessionID: "s-native", Launcher: "claude", Agent: "claude", Model: "claude-opus-5",
			Status: proto.StatusIdle, UpdatedAt: base, TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnError: "You've hit your session limit · resets 12pm (UTC)", TurnErrorResetsAt: &reset,
		}
		nativeSess.SetQuotaScope("acct-a")
		snap.AddSession("m1", nativeSess, "native:claude", false)

		snap.AddHealth("m1", "agy@work", "native:agy", proto.ChannelNative, "agy", "failing", "usage_limit", "", "agy-profile:work", "quota", []string{"model:gemini-pro"}, &reset, map[string]time.Time{"model:gemini-pro": reset}, base, true)

		if blocked, _ := snap.Check(NewQuotaTarget("m1", "claude", "native:claude", "acct-a", "sonnet", nil, false)); !blocked {
			t.Fatal("native acct-a session limit must block sonnet on acct-a")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "claude", "native:claude", "acct-b", "sonnet", nil, false)); blocked {
			t.Fatal("native acct-a session limit must not block acct-b")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "agy@work", "native:agy", "", "gemini-pro", nil, true)); !blocked {
			t.Fatal("agy@work gemini-pro must be blocked")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "agy", "native:agy", "", "gemini-pro", nil, true)); blocked {
			t.Fatal("agy@work must not block plain agy")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "agy@personal", "native:agy", "", "gemini-pro", nil, true)); blocked {
			t.Fatal("agy@work must not block agy@personal")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "agy@work", "native:agy", "", "gemini-flash", nil, true)); blocked {
			t.Fatal("agy@work gemini-pro must not block gemini-flash")
		}
	})

	// 6. SessionUsageLimited skips agy@profile and <synthetic> gateway sessions with RequestedModel.
	t.Run("session_usage_limited_helpers", func(t *testing.T) {
		if SessionUsageLimited(proto.Session{
			Launcher: "agy@work", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset,
		}, base) {
			t.Fatal("SessionUsageLimited must skip agy@profile")
		}
		if SessionUsageLimited(proto.Session{
			Launcher: "relay", Model: "<synthetic>", RequestedModel: quotaStrPtr("provider/m1"),
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnError:         "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 12:00 UTC (in 2h)",
			TurnErrorResetsAt: &reset,
		}, base) {
			t.Fatal("SessionUsageLimited must treat <synthetic>+RequestedModel gateway 429 as model-scoped")
		}
		if got := ResolveOverallOutcome(0, 0, assistantwire.SelfCheckAutopullCooldown, true); got != assistantwire.SelfCheckAutopullQuotaLimit {
			t.Fatalf("ResolveOverallOutcome(0,0,cooldown,true) = %q, want quota_limit", got)
		}
		if got := ResolveOverallOutcome(1, 0, assistantwire.SelfCheckAutopullQuotaLimit, true); got != assistantwire.SelfCheckAutopullWoken {
			t.Fatalf("ResolveOverallOutcome(1,0,quota_limit,true) = %q, want woken", got)
		}
		for _, skip := range []assistantwire.SelfCheckAutopullOutcome{
			assistantwire.SelfCheckAutopullNoBoundRepo,
			assistantwire.SelfCheckAutopullQualityBackoff,
			assistantwire.SelfCheckAutopullPendingDecision,
		} {
			if got := ResolveOverallOutcome(0, 0, skip, true); got != assistantwire.SelfCheckAutopullQuotaLimit {
				t.Fatalf("ResolveOverallOutcome(0,0,%q,true) = %q, want quota_limit", skip, got)
			}
		}
	})

	// 7. Cross-class (multiModel vs native), cross-protocol, and legacy health family extraction.
	t.Run("cross_class_protocol_and_legacy_family", func(t *testing.T) {
		snap := NewQuotaSnapshot(base, canon)
		snap.AddAccountLimit("m1", "relay-a", "", "ch-relay\x00anthropic", "claude:shared", "claude-opus-5", "429", true, reset, base, false)
		snap.AddAccountLimit("m1", "claude", "", "native:claude", "claude:shared", "", "You've hit your session limit.", false, reset, base, false)
		snap.AddHealth("m1", "claude-fam", "native:claude-fam", proto.ChannelNative, "claude", "failing", "usage_limit", "", "", "You've hit your Opus limit", nil, &reset, nil, base, false)
		// Single-model managed CLI (multiModel=false) still blocks whole launcher on non-gateway error (Nit 3).
		snap.AddHealth("m1", "managed-single", "managed-single", proto.ChannelManaged, "claude", "failing", "usage_limit", "", "", "usage limit", nil, &reset, nil, base, false)

		// relay-a does not block native claude's claude-opus-5 (only claude's own session limit does), and claude does not block relay-a's sonnet.
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "relay-a", "ch-relay\x00anthropic", "claude:shared", "claude-sonnet-5", nil, true)); blocked {
			t.Fatal("native claude session limit must not block relay-a on shared scope")
		}
		// Same managed channel + protocol alias matches; different protocol does not.
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "relay-b", "ch-relay\x00anthropic", "claude:shared", "claude-opus-5", nil, true)); !blocked {
			t.Fatal("relay-b sharing channel+protocol should match relay-a limit")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "relay-codex", "ch-relay\x00openai_responses", "claude:shared", "claude-opus-5", nil, true)); blocked {
			t.Fatal("relay-codex on different protocol must not match relay-a limit")
		}
		// Distinct shell gateway does not match on shared scope alone.
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "shell-gw", "shell:shell-gw", "claude:shared", "claude-opus-5", nil, true)); blocked {
			t.Fatal("distinct shell-gw must not match relay-a on shared scope")
		}
		// Legacy native health record without LimitModels extracts family from errText (P2-6).
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "claude-fam", "native:claude-fam", "", "claude-opus-5", nil, false)); !blocked {
			t.Fatal("legacy Opus family health record must block claude-opus-5")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "claude-fam", "native:claude-fam", "", "claude-sonnet-5", nil, false)); blocked {
			t.Fatal("legacy Opus family health record must not block claude-sonnet-5")
		}
		if blocked, _ := snap.Check(NewQuotaTarget("m1", "managed-single", "managed-single", "", "any-model", nil, false)); !blocked {
			t.Fatal("single-model managed launcher (multiModel=false) must remain launcher-scoped")
		}
	})
}
