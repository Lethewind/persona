package execpolicy

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestSnapshotIsDetachedAndInvalidationFencesLateFetch(t *testing.T) {
	var store PolicyStore
	cfg := proto.AssistantLark{
		OutboundDocBriefMode: proto.OutboundComposeModeEnforce,
		WriteBoundary:        proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/work"}, OSSandbox: true},
		Gates:                []proto.CommandGate{{Command: "example", Auth: &proto.GateAuth{Header: "X-Test"}, Env: map[string]string{"base": "one"}, Rules: []proto.LarkRule{{Action: "allow", Body: map[string]any{"nested": []any{"one"}}}}}},
		CLI:                  &proto.LarkCLI{Bin: "one"}, MCPServers: []proto.AssistantMCPServer{{Args: []string{"one"}}},
		Policy: proto.CommandGatePolicy{
			Rules:               []proto.CommandGateRule{{Prefix: []string{"one"}, Action: proto.CommandGateActionDeny}},
			ReadOnlyCLIPrefixes: [][]string{{"demo-cli", "list"}},
		},
	}
	old, changed, ok := store.Publish(store.Snapshot(), cfg, time.Now())
	if !ok || !changed || !old.Verified() {
		t.Fatal("first publish failed")
	}
	for _, v := range []proto.AssistantLark{cfg, old.Config()} {
		v.Gates[0].Auth.Header = "changed"
		v.Gates[0].Env["base"] = "changed"
		v.Gates[0].Rules[0].Body["nested"].([]any)[0] = "changed"
		v.WriteBoundary.WritableRoots[0] = "/"
		v.CLI.Bin = "changed"
		v.MCPServers[0].Args[0] = "changed"
		v.Policy.Rules[0].Prefix[0] = "changed"
		v.Policy.ReadOnlyCLIPrefixes[0][1] = "changed"
	}
	got := store.Snapshot().Config()
	if got.Gates[0].Auth.Header != "X-Test" || got.Gates[0].Env["base"] != "one" || got.Gates[0].Rules[0].Body["nested"].([]any)[0] != "one" || got.WriteBoundary.WritableRoots[0] != "/work" || got.CLI.Bin != "one" || got.MCPServers[0].Args[0] != "one" || got.Policy.Rules[0].Prefix[0] != "one" || got.Policy.ReadOnlyCLIPrefixes[0][1] != "list" {
		t.Fatal("shared mutable policy data")
	}
	store.Keep("session", got.WriteBoundary)
	store.Invalidate()
	current, _, ok := store.Publish(old, cfg, time.Now())
	if ok || current.Verified() || !current.Invalid() || current.Config().Gates[0].Rules[0].Action != "deny" || current.Config().OutboundDocBriefMode != "" ||
		len(current.Config().Policy.ReadOnlyCLIPrefixes) != 0 {
		t.Fatal("late fetch restored invalidated allow or stale OutboundDocBriefMode")
	}
	if old.Config().Gates[0].Rules[0].Action != "allow" || old.Config().OutboundDocBriefMode != proto.OutboundComposeModeEnforce {
		t.Fatal("invalidation changed a prior snapshot")
	}
	if b := store.Launch("session"); !b.OSSandbox || len(b.WritableRoots) != 0 {
		t.Fatalf("unverified launch: %+v", b)
	}
}

func TestUnknownPolicyProtectsFilesUntilVerifiedOff(t *testing.T) {
	var store PolicyStore
	home := t.TempDir()
	write := func(b writeboundary.Boundary) writeboundary.Decision {
		return b.CheckPaths(home, []string{filepath.Join(home, "notes")})
	}
	check := func(s Snapshot, op func(writeboundary.Boundary) writeboundary.Decision) writeboundary.Decision {
		return s.Check(true, false, home, func(proto.AssistantWriteBoundary) []string {
			t.Fatal("read writable roots without verified protection")
			return nil
		}, "unknown", op)
	}
	unknown := store.Snapshot()
	if d := check(unknown, write); d.Action() != writeboundary.Deny || d.Reason() != "unknown" {
		t.Fatalf("unverified write: %v", d)
	}
	off, _, _ := store.Publish(unknown, proto.AssistantLark{}, time.Now())
	if d := check(off, write); d.Action() == writeboundary.Deny {
		t.Fatal("verified off treated as unknown")
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()
	shell := func(b writeboundary.Boundary) writeboundary.Decision {
		return b.CheckTool("Bash", home, []byte(`{"command":"echo x > out"}`))
	}
	noSB, _, _ := store.Publish(off, proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}}, time.Now())
	withSB, _, _ := store.Publish(noSB, proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}}, time.Now())
	roots := []string{filepath.Join(home, "allowed")}
	key := writeboundary.ConfinementKey(home, true, true, roots)
	for _, tc := range []struct {
		snap Snapshot
		key  string
		want writeboundary.Action
	}{
		{unknown, key, writeboundary.Deny}, {noSB, key, writeboundary.Deny}, {withSB, "", writeboundary.Deny}, {withSB, key, writeboundary.Pass},
	} {
		if d := tc.snap.CheckWithOSConfinement(true, false, tc.key, home, func(proto.AssistantWriteBoundary) []string { return roots }, "unknown", shell); d.Action() != tc.want {
			t.Fatalf("key=%q want=%v got=%+v", tc.key, tc.want, d)
		}
	}
}

// A start under a verified policy with the boundary on brings what is kept for the conversation up to date, also when
// the start then fails; one with it off forgets it. What a connection hands over goes before what the next one read from
// the record of protected starts.
func TestLaunchKeepsTheEvidenceUpToDate(t *testing.T) {
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	sandboxed := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	var store PolicyStore
	store.Keep("conv", proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm})
	store.Publish(store.Snapshot(), proto.AssistantLark{WriteBoundary: enforced}, time.Now())
	store.Launch("conv")
	if got := store.Launches().kept["conv"]; !got.Equal(enforced) {
		t.Fatalf("after a start under the policy kept %+v, want it brought up to date", got)
	}
	store.Publish(store.Snapshot(), proto.AssistantLark{}, time.Now())
	if got := store.Launch("conv"); !got.IsZero() || store.HasLaunch("conv") {
		t.Fatalf("with the boundary off it starts with %+v, kept %v", got, store.HasLaunch("conv"))
	}

	var next PolicyStore
	next.Keep("conv", enforced) // read from the record
	next.Keep("other", enforced)
	handed := Launches{}
	handed.Keep("conv", sandboxed)
	next.Adopt(&handed)
	if got := next.Launch("conv"); !got.Equal(sandboxed) || !next.HasLaunch("other") {
		t.Fatalf("after the hand-over kept %+v, want the connection's own; the record's other one %v", got, next.HasLaunch("other"))
	}
}
