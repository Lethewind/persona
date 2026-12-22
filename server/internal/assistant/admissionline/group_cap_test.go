package admissionline

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGroupCapAndMatcher(t *testing.T) {
	canonical := func(m string) string {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "host-a":
			return "machine-a"
		case "host-b":
			return "machine-b"
		default:
			return strings.TrimSpace(m)
		}
	}

	// 1. Unscoped global launcher group matches any machine (including empty) and trims launcher names.
	global := GroupCapOf(assistantwire.LauncherGroup{
		Name:      "global-agy",
		Launchers: []string{" agy ", "", "agy-fast"},
		Cap:       10,
	})
	if global.Name() != "global-agy" || global.Cap() != 10 || global.MachineScoped() || len(global.Machines()) != 0 {
		t.Fatalf("GroupCapOf = name=%q cap=%d scoped=%v machines=%v", global.Name(), global.Cap(), global.MachineScoped(), global.Machines())
	}
	gm := global.Matcher(canonical)
	if gm.Empty() {
		t.Fatal("global matcher should not be empty")
	}
	if !gm.AllowsLauncher("agy") || !gm.AllowsLauncher(" agy-fast ") || gm.AllowsLauncher("other") || gm.AllowsLauncher("") {
		t.Fatal("global launcher matching mismatch")
	}
	for _, machine := range []string{"machine-a", "machine-b", "any-machine", ""} {
		if !gm.AllowsMachine(machine) {
			t.Fatalf("unscoped global group rejected machine %q", machine)
		}
	}

	// 2. Machine-scoped explicit pool canonicalizes aliases, trims whitespace, deduplicates, and rejects outside/empty machines.
	scoped := PoolGroupCap("pool:pool-beta", []string{" agy "}, []string{"  host-b ", "machine-b", "", "   "}, true, 2)
	if scoped.Name() != "pool:pool-beta" || scoped.Cap() != 2 || !scoped.MachineScoped() || !slices.Equal(scoped.Machines(), []string{"  host-b ", "machine-b", "", "   "}) {
		t.Fatalf("PoolGroupCap scoped = name=%q cap=%d scoped=%v machines=%v", scoped.Name(), scoped.Cap(), scoped.MachineScoped(), scoped.Machines())
	}
	sm := scoped.Matcher(canonical)
	if sm.Empty() {
		t.Fatal("scoped matcher with machine-b should not be empty")
	}
	if !sm.AllowsLauncher("agy") || sm.AllowsLauncher("other") {
		t.Fatal("scoped launcher matching mismatch")
	}
	if !sm.AllowsMachine("machine-b") || !sm.AllowsMachine(" machine-b ") {
		t.Fatal("scoped matcher rejected canonical member machine-b")
	}
	for _, outside := range []string{"machine-a", "host-a", "host-b", "", "   "} {
		if sm.AllowsMachine(outside) {
			t.Fatalf("scoped matcher unexpectedly allowed %q", outside)
		}
	}

	// 3. Machine-scoped explicit pool with zero machines (or whitespace only) reports Empty()=true and allows no machines.
	for _, machines := range [][]string{nil, {}, {"", "   "}} {
		emptyScoped := PoolGroupCap("pool:empty", []string{"agy"}, machines, true, 2)
		em := emptyScoped.Matcher(canonical)
		if !em.Empty() {
			t.Fatalf("empty explicit pool (%v) must report Empty()=true", machines)
		}
		if em.AllowsMachine("machine-a") || em.AllowsMachine("machine-b") || em.AllowsMachine("") {
			t.Fatalf("empty explicit pool (%v) allowed a machine", machines)
		}
	}

	// 4. Unscoped pool (auto_matching) drops machines slice and matches every computer.
	autoPool := PoolGroupCap("pool:pool-auto", []string{"agy"}, []string{"machine-a"}, false, 4)
	if autoPool.MachineScoped() || len(autoPool.Machines()) != 0 {
		t.Fatalf("unscoped PoolGroupCap kept machines: scoped=%v machines=%v", autoPool.MachineScoped(), autoPool.Machines())
	}
	am := autoPool.Matcher(nil)
	if am.Empty() || !am.AllowsMachine("machine-b") {
		t.Fatal("unscoped pool matcher must match any machine")
	}

	// 5. Empty launchers reports Empty()=true even when unscoped.
	noLaunchers := PoolGroupCap("pool:none", []string{" ", ""}, nil, false, 2)
	if !noLaunchers.Matcher(nil).Empty() {
		t.Fatal("group with no launchers must report Empty()=true")
	}

	// 6. Nil canonical callback trims machine names directly.
	nilCanon := PoolGroupCap("pool:raw", []string{"agy"}, []string{" machine-b "}, true, 1).Matcher(nil)
	if nilCanon.Empty() || !nilCanon.AllowsMachine("machine-b") || nilCanon.AllowsMachine("machine-a") {
		t.Fatal("nil canonical matcher mismatch")
	}

	// 7. ClaimNames deduplicates shared names, skips empty or non-positive cap groups, and retains a name
	// when an earlier entry has Cap <= 0 and a later entry with the same name has Cap > 0.
	gotNames := ClaimNames([]GroupCap{
		PoolGroupCap("recovered-group", []string{"agy"}, []string{"machine-b"}, true, 0),
		GroupCapOf(assistantwire.LauncherGroup{Name: "global-agy", Launchers: []string{"agy"}, Cap: 10}),
		PoolGroupCap("pool:pool-beta", []string{"agy"}, []string{"machine-b"}, true, 2),
		PoolGroupCap("global-agy", []string{"agy"}, []string{"machine-b"}, true, 2),
		PoolGroupCap("recovered-group", []string{"agy"}, []string{"machine-b"}, true, 3),
		PoolGroupCap("pool:zero", []string{"agy"}, []string{"machine-b"}, true, 0),
		PoolGroupCap("", []string{"agy"}, []string{"machine-b"}, true, 3),
	})
	if !slices.Equal(gotNames, []string{"global-agy", "pool:pool-beta", "recovered-group"}) {
		t.Fatalf("ClaimNames = %v, want [global-agy pool:pool-beta recovered-group]", gotNames)
	}

	// 8. Defensive slice isolation: mutating caller inputs or accessor outputs never mutates GroupCap internals.
	inLaunchers := []string{"agy"}
	inMachines := []string{"machine-b"}
	isolated := PoolGroupCap("pool:isolated", inLaunchers, inMachines, true, 2)
	inLaunchers[0] = "mutated-launcher"
	inMachines[0] = "mutated-machine"
	outLaunchers := isolated.Launchers()
	outMachines := isolated.Machines()
	outLaunchers[0] = "mutated-out-launcher"
	outMachines[0] = "mutated-out-machine"
	if !slices.Equal(isolated.Launchers(), []string{"agy"}) || !slices.Equal(isolated.Machines(), []string{"machine-b"}) {
		t.Fatalf("GroupCap leaked mutable slice reference: launchers=%v machines=%v", isolated.Launchers(), isolated.Machines())
	}
	inGlobal := assistantwire.LauncherGroup{Name: "global-iso", Launchers: []string{"agy"}, Cap: 3}
	isoGlobal := GroupCapOf(inGlobal)
	inGlobal.Launchers[0] = "mutated-global"
	if !slices.Equal(isoGlobal.Launchers(), []string{"agy"}) {
		t.Fatalf("GroupCapOf leaked mutable slice reference: launchers=%v", isoGlobal.Launchers())
	}

	// 9. Canonical callback returning empty/whitespace for every member leaves matcher Empty()=true and denies all machines.
	blankCanon := PoolGroupCap("pool:blank-canon", []string{"agy"}, []string{"host-b", "machine-b"}, true, 2).
		Matcher(func(string) string { return "   " })
	if !blankCanon.Empty() {
		t.Fatal("matcher whose canonicalizer drops all members must report Empty()=true")
	}
	if blankCanon.AllowsMachine("machine-b") || blankCanon.AllowsMachine("host-b") || blankCanon.AllowsMachine("") {
		t.Fatal("matcher with empty canonicalized machine set allowed a machine")
	}
}

// A pool group counts its own work and work no pool started, never work another pool started; a global launcher
// group counts every owner.
func TestGroupCapOwnedByLeavesOutOtherPools(t *testing.T) {
	base := PoolGroupCap("pool:deploy", []string{"claude"}, []string{"m1"}, true, 1)
	if base.Pool() != "" || !base.Matcher(nil).AllowsOwner("general") {
		t.Fatal("a group with no pool must count every owner")
	}
	g := base.OwnedBy(" deploy ")
	if g.Pool() != "deploy" || g.Name() != "pool:deploy" || g.Cap() != 1 || !g.MachineScoped() || !slices.Equal(g.Machines(), []string{"m1"}) {
		t.Fatalf("OwnedBy changed the group: pool=%q name=%q cap=%d scoped=%v machines=%v", g.Pool(), g.Name(), g.Cap(), g.MachineScoped(), g.Machines())
	}
	m := g.Matcher(nil)
	if !m.AllowsOwner("deploy") || !m.AllowsOwner("") || !m.AllowsOwner(" ") {
		t.Fatal("a pool group must count its own work and work no pool started")
	}
	if m.AllowsOwner("general") {
		t.Fatal("a pool group counted work another pool started")
	}
	if !m.AllowsMachine("m1") || m.AllowsMachine("m2") || !m.AllowsLauncher("claude") {
		t.Fatal("OwnedBy must keep the machine scope and launchers")
	}
	global := GroupCapOf(assistantwire.LauncherGroup{Name: "global", Launchers: []string{"claude"}, Cap: 2})
	if !global.Matcher(nil).AllowsOwner("general") || !global.Matcher(nil).AllowsOwner("deploy") {
		t.Fatal("a global launcher group must count every pool's work")
	}
}
