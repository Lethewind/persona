package nodekit

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSwitchAdmissionOnlyHoldsAfterFreshUncontestedProof(t *testing.T) {
	a := new(SwitchAdmission)
	idle := func(context.Context) bool { return true }
	enter := func() func() {
		done, err := a.Enter()
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	finish := enter()
	if a.inspect(t.Context(), idle) != "" {
		t.Fatal("proof issued for admitted work")
	}
	finish()
	if p := a.inspect(t.Context(), func(context.Context) bool { enter()(); return true }); p != "" {
		t.Fatal("work submitted and completed during a scan did not invalidate it")
	}
	p := a.inspect(t.Context(), idle)
	enter()()
	if p == "" || a.confirm(t.Context(), p, idle) {
		t.Fatal("activity after inspection allowed a switch")
	}
	ctx, cancel := context.WithCancel(t.Context())
	if p := a.inspect(ctx, func(context.Context) bool { cancel(); return true }); p != "" {
		t.Fatal("cancelled inspection produced proof")
	}
	p = a.inspect(t.Context(), idle)
	a.validUntil = time.Now().Add(-time.Second)
	if a.confirm(t.Context(), p, idle) {
		t.Fatal("stale proof accepted")
	}
	p = a.inspect(t.Context(), idle)
	if a.confirm(t.Context(), "", idle) || a.confirm(t.Context(), "wrong", idle) || !a.confirm(t.Context(), p, idle) || a.confirm(t.Context(), p, idle) {
		t.Fatal("proof not single use")
	}
	if _, err := a.Enter(); err == nil {
		t.Fatal("accepted a new turn during release")
	}
	a.heldUntil = time.Now().Add(-time.Second)
	enter()()
}

func TestSwitchRejectsOverlappingScans(t *testing.T) {
	var a SwitchAdmission
	ok := func(context.Context) bool { return true }
	if p := a.inspect(t.Context(), func(ctx context.Context) bool {
		if a.inspect(ctx, ok) != "" {
			t.Fatal("overlapping probe succeeded")
		}
		return false
	}); p != "" {
		t.Fatal("partial inspection issued proof")
	}
}

func TestNativeActivityRecheckedBehindAdmission(t *testing.T) {
	var a SwitchAdmission
	quiet := func(context.Context) bool { return true }
	proof := a.inspect(t.Context(), quiet)
	checked := false
	if a.confirm(t.Context(), proof, func(context.Context) bool {
		checked = true
		if _, err := a.Enter(); err == nil {
			t.Fatal("new send admitted during final native read")
		}
		// An independently started CLI task appeared since the first probe.
		return false
	}) || !checked {
		t.Fatal("native state changed before release")
	}
	done, err := a.Enter()
	if err != nil {
		t.Fatalf("a failed verification held admission: %v", err)
	}
	done()
	if a.confirm(t.Context(), proof, quiet) {
		t.Fatal("reused a failed proof")
	}
}

func TestTerminalBlocksSwitchBeforeSessionBinding(t *testing.T) {
	a := host.Agent{PaneID: "p", Agent: "claude"}
	for _, status := range []string{"", proto.StatusUnknown, proto.StatusBlocked, proto.StatusWorking, proto.StatusInterrupted, "future"} {
		a.AgentStatus = status
		if !TerminalBlocksSwitch(a) {
			t.Errorf("unbound %q agent admitted", status)
		}
	}
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusOffline} {
		a.AgentStatus = status
		if TerminalBlocksSwitch(a) {
			t.Errorf("quiet %q pane blocked", status)
		}
	}
	a.AgentStatus = proto.StatusIdle
	for _, change := range []func(*host.Agent){
		func(b *host.Agent) { b.TurnStatus = proto.StatusWorking },
		func(b *host.Agent) { b.Attention = "approval" },
		func(b *host.Agent) { b.RestoreFailed = true },
		func(b *host.Agent) { b.PaneID = "" },
		func(b *host.Agent) { b.Agent = "" },
		func(b *host.Agent) { b.OSC7501 = &dialogwire.OSC7501Status{State: dialogwire.OSC7501Blocked} },
	} {
		b := a
		change(&b)
		if !TerminalBlocksSwitch(b) {
			t.Errorf("missing or contradictory observation: %+v", b)
		}
	}
}
