package larkgateport

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveHookBypassMode(t *testing.T) {
	if got := ResolveHookBypassMode("", proto.ModeBypass, false, false, false, false, true); got != proto.ModeBypass {
		t.Fatalf("unset headless assistant = %q, want %q", got, proto.ModeBypass)
	}
	if got := ResolveHookBypassMode(proto.ModeDefault, proto.ModeBypass, true, false, false, false, true); got != proto.ModeDefault {
		t.Fatalf("explicit default mode = %q, want %q", got, proto.ModeDefault)
	}
	if got := ResolveHookBypassMode(proto.ModePlan, proto.ModeBypass, false, false, false, false, true); got != proto.ModePlan {
		t.Fatalf("plan mode = %q, want %q", got, proto.ModePlan)
	}
	if got := ResolveHookBypassMode("", proto.ModeBypass, false, false, true, false, true); got != "" {
		t.Fatalf("guest session = %q, want empty", got)
	}
	if got := ResolveHookBypassMode("", proto.ModeBypass, false, false, false, true, true); got != "" {
		t.Fatalf("inbox session = %q, want empty", got)
	}
}

func TestEvaluateUnattended(t *testing.T) {
	// Unattended full access allows in bypass, never for guest/inbox/plan/invalid.
	pol := proto.CommandGatePolicy{UnattendedFullAccess: true}
	if allow, grant, _ := EvaluateUnattended(NewUnattendedCheck(pol, proto.ModeBypass, false, false, false, false, true, false, false, false, false, false, true, true)); !allow || !grant {
		t.Fatalf("unattended_full_access in bypass = (%v,%v), want (true,true)", allow, grant)
	}
	if allow, _, _ := EvaluateUnattended(NewUnattendedCheck(pol, proto.ModeBypass, true, false, false, false, true, false, false, false, false, false, true, true)); allow {
		t.Fatal("guest must not bypass")
	}
	if allow, _, _ := EvaluateUnattended(NewUnattendedCheck(pol, proto.ModePlan, false, false, false, false, true, false, false, false, false, false, true, true)); allow {
		t.Fatal("plan mode must not bypass")
	}

	// Trusted CLI allows lark-cli scripts in bypass but not owner IM sends.
	trusted := proto.CommandGatePolicy{TrustedCLIs: []string{"lark-cli"}}
	if allow, grant, _ := EvaluateUnattended(NewUnattendedCheck(trusted, proto.ModeBypass, false, false, false, false, true, false, false, false, false, false, true, true)); !allow || grant {
		t.Fatalf("trusted_clis = (%v,%v), want (true,false)", allow, grant)
	}
	if allow, _, _ := EvaluateUnattended(NewUnattendedCheck(trusted, proto.ModeBypass, false, false, false, false, true, true, false, false, false, false, true, true)); allow {
		t.Fatal("trusted_clis must block user message send")
	}

	// Mode off allows non-plan local assistant sessions, never inbox or invalid config.
	off := proto.CommandGatePolicy{Mode: proto.CommandGateModeOff}
	if allow, grant, _ := EvaluateUnattended(NewUnattendedCheck(off, proto.ModeDefault, false, false, false, false, true, false, false, false, false, false, true, true)); !allow || !grant {
		t.Fatalf("mode=off default assistant = (%v,%v), want (true,true)", allow, grant)
	}
	if allow, _, _ := EvaluateUnattended(NewUnattendedCheck(off, proto.ModeDefault, false, false, true, false, true, false, false, false, false, false, true, true)); allow {
		t.Fatal("mode=off in inbox must not allow")
	}
	if allow, _, _ := EvaluateUnattended(NewUnattendedCheck(off, proto.ModeDefault, false, false, false, true, true, false, false, false, false, false, true, true)); allow {
		t.Fatal("mode=off with invalid config must not allow")
	}
}

func TestAllowsLarkCLIApproval(t *testing.T) {
	if !AllowsLarkCLIApproval(proto.CommandGatePolicy{UnattendedFullAccess: true}, proto.ModeBypass, false, false, false, true, false) {
		t.Fatal("unattended_full_access in bypass should allow")
	}
	if !AllowsLarkCLIApproval(proto.CommandGatePolicy{TrustedCLIs: []string{"lark-cli"}}, proto.ModeBypass, false, false, false, false, true) {
		t.Fatal("trusted_clis non-send in bypass should allow")
	}
	if AllowsLarkCLIApproval(proto.CommandGatePolicy{TrustedCLIs: []string{"lark-cli"}}, proto.ModeBypass, false, false, false, true, false) {
		t.Fatal("trusted_clis user message send must not allow")
	}
	if AllowsLarkCLIApproval(proto.CommandGatePolicy{Mode: proto.CommandGateModeOff}, proto.ModePlan, false, false, false, false, true) {
		t.Fatal("plan mode must never allow")
	}
	if AllowsLarkCLIApproval(proto.CommandGatePolicy{TrustedCLIs: []string{"lark-cli"}}, proto.ModeBypass, false, false, false, false, false) {
		t.Fatal("CLI trust alone must not grant writes or unclassified runtime invocations")
	}
}
