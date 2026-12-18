package assistantwire

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestNoticeKind(t *testing.T) {
	for _, tt := range []struct {
		kind NoticeKind
		wire string
	}{
		{NoticeReport(), `"report"`},
		{NoticePush(), `"push"`},
		{NoticeTask(), `"task"`},
	} {
		if !tt.kind.Known() {
			t.Errorf("%#v: want a known notice kind", tt.kind)
		}
		if got, err := json.Marshal(tt.kind); err != nil || string(got) != tt.wire {
			t.Errorf("marshal %#v = %s, %v, want %s", tt.kind, got, err, tt.wire)
		}
	}
}

func TestUnknownNoticeKindIsADefect(t *testing.T) {
	for _, raw := range []string{"", "unknown"} {
		t.Run(raw, func(t *testing.T) {
			kind := NoticeKind{wire: raw}
			if kind.Known() {
				t.Fatalf("%q is not a notice kind", raw)
			}
			defer func() {
				r := recover()
				want := fmt.Sprintf("assistantwire.NoticeKind: unknown notice kind %q", raw)
				if err, ok := r.(error); !ok || err.Error() != want {
					t.Errorf("RequireKnown panic = %v, want %q", r, want)
				}
			}()
			kind.RequireKnown()
		})
	}
}

func TestSelfCheckAutopullOutcomeValid(t *testing.T) {
	valid := []SelfCheckAutopullOutcome{
		SelfCheckAutopullWoken,
		SelfCheckAutopullReplenishWoken,
		SelfCheckAutopullNoReadyTodos,
		SelfCheckAutopullAllRestOrExternal,
		SelfCheckAutopullNoBoundRepo,
		SelfCheckAutopullAtCap,
		SelfCheckAutopullCooldown,
		SelfCheckAutopullQualityBackoff,
		SelfCheckAutopullLeaderBusy,
		SelfCheckAutopullPendingDecision,
		SelfCheckAutopullQuotaLimit,
		SelfCheckAutopullNoHeadroom,
		SelfCheckAutopullLeaderOffline,
		SelfCheckAutopullPolicyBlocked,
		SelfCheckAutopullTickCap,
		SelfCheckAutopullDisabled,
		SelfCheckAutopullNotYetSwept,
	}
	for _, o := range valid {
		if !o.Valid() {
			t.Fatalf("outcome %q should be valid", o)
		}
	}
	for _, bad := range []SelfCheckAutopullOutcome{"", "unknown_reason"} {
		if bad.Valid() {
			t.Fatalf("outcome %q should be invalid", bad)
		}
	}
}

func TestSelfCheckRecCodeValid(t *testing.T) {
	valid := []SelfCheckRecCode{
		SelfCheckRecStandingAuthBot,
		SelfCheckRecModelFallback,
		SelfCheckRecCardLedgerBugs,
		SelfCheckRecStalledBacklog,
		SelfCheckRecAutoReviewBlocked,
		SelfCheckRecKeepManualBoundary,
		SelfCheckRecHealthyDay,
		SelfCheckRecInstructionBloat,
		SelfCheckRecAutopullInactive,
		SelfCheckRecAutopullQuotaLimit,
	}
	for _, c := range valid {
		if !c.Valid() {
			t.Fatalf("recommendation code %q should be valid", c)
		}
	}
	for _, bad := range []SelfCheckRecCode{"", "unknown_rec"} {
		if bad.Valid() {
			t.Fatalf("recommendation code %q should be invalid", bad)
		}
	}
}

func TestNativeAccountAndGatewayQuotaText(t *testing.T) {
	gwFull := "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 2026-12-18 15:04 UTC (in 60m) with extra trailing detail past 160 bytes"
	gwTrunc := gwFull[:160]
	if !GatewayQuotaText(gwFull) || !GatewayQuotaText(gwTrunc) {
		t.Fatalf("GatewayQuotaText should match full and 160-byte truncated error")
	}
	for _, text := range []string{
		"You've hit your session limit · resets 4:20pm (UTC)",
		"You’ve hit your weekly limit · resets Sep 28, 4pm (UTC)",
		"You've hit your usage limit.",
		"  You've hit your session limit " + "extra detail beyond 160 chars",
	} {
		if !NativeAccountUsageLimitText(text) {
			t.Errorf("NativeAccountUsageLimitText(%q) = false, want true", text)
		}
	}
	for _, text := range []string{
		"",
		"You've hit your Opus limit · resets 4:20pm",
		"You've hit your sonnet limit · resets 4:20pm",
		"You've hit your Haiku 4 limit",
		"You've hit your target of 90%. Next, the rate limit applies.",
		gwFull,
		gwTrunc,
		"RESOURCE_EXHAUSTED: Individual quota reached",
		"Quoted: You've hit your session limit",
	} {
		if NativeAccountUsageLimitText(text) {
			t.Errorf("NativeAccountUsageLimitText(%q) = true, want false", text)
		}
	}
}

func TestResolvedLaunchWireSwappedLauncher(t *testing.T) {
	for _, kind := range []LaunchNoticeKind{
		LaunchNoticeLauncherSwapped,
		LaunchNoticeNote,
		LaunchNoticePairSwitchedReadonly,
		LaunchNoticePairSwitchedUnhealthy, LaunchNoticePairSwitchedSignedOut,
	} {
		r := ResolvedLaunchWire{Notices: []LaunchNoticeWire{{Kind: kind}}}
		if !r.SwappedLauncher() {
			t.Errorf("SwappedLauncher(%q) = false, want true", kind)
		}
	}
	for _, kind := range []LaunchNoticeKind{
		LaunchNoticeModelUnverified,
		LaunchNoticeDefaultModelReplaced,
		LaunchNoticeDefaultEffortDropped,
		LaunchNoticeDefaultSpeedDowngraded,
		LaunchNoticeCapabilityClamped,
		LaunchNoticeBridgedExperimental,
		LaunchNoticePairUsedUnhealthy,
	} {
		r := ResolvedLaunchWire{Notices: []LaunchNoticeWire{{Kind: kind}}}
		if r.SwappedLauncher() {
			t.Errorf("SwappedLauncher(%q) = true, want false", kind)
		}
	}
	if (ResolvedLaunchWire{}).SwappedLauncher() {
		t.Error("SwappedLauncher(empty) = true, want false")
	}
}
