package execpolicy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestCheckWithOSConfinementBindsToActiveWriteProfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("OS write sandbox confinement requires Darwin or Linux")
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()

	home := t.TempDir()
	rootA := filepath.Join(home, "root-a")
	rootB := filepath.Join(home, "root-b")
	for _, d := range []string{rootA, rootB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	aliasA := filepath.Join(home, "alias-a")
	if err := os.Symlink(rootA, aliasA); err != nil {
		t.Fatal(err)
	}

	publish := func(store *PolicyStore, mode proto.AssistantWriteMode, osSandbox bool, roots []string) Snapshot {
		t.Helper()
		cfg := proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{
			Mode: mode, OSSandbox: osSandbox, WritableRoots: roots,
		}}
		snap, _, ok := store.Publish(store.Snapshot(), cfg, time.Now())
		if !ok {
			t.Fatal("publish failed")
		}
		return snap
	}
	checkShell := func(snap Snapshot, key string) writeboundary.Decision {
		return snap.CheckWithOSConfinement(true, false, key, home, func(b proto.AssistantWriteBoundary) []string {
			return b.WritableRoots
		}, "policy unknown", func(b writeboundary.Boundary) writeboundary.Decision {
			return b.CheckTool("Bash", home, []byte(`{"command":"git status"}`))
		})
	}

	var store PolicyStore
	wideKey := writeboundary.ConfinementKey(home, true, true, []string{"~/root-a", rootB})
	equivWideKey := writeboundary.ConfinementKey(home, true, true, []string{rootB, aliasA})
	tightKey := writeboundary.ConfinementKey(home, true, true, []string{rootA})

	// Matching active profile passes shell in both enforce and confirm modes (zero false positives).
	snap := publish(&store, proto.AssistantWriteEnforce, true, []string{rootA, rootB})
	if d := checkShell(snap, wideKey); d.Action() != writeboundary.Pass {
		t.Fatalf("matching enforce key blocked shell: %+v", d)
	}
	if d := checkShell(snap, equivWideKey); d.Action() != writeboundary.Pass {
		t.Fatalf("canonical equivalent key blocked shell: %+v", d)
	}
	snapConfirm := publish(&store, proto.AssistantWriteConfirm, true, []string{rootA, rootB})
	if d := checkShell(snapConfirm, wideKey); d.Action() != writeboundary.Pass {
		t.Fatalf("matching confirm key blocked shell: %+v", d)
	}

	// Tightening writable_roots invalidates the old wider sandbox key in both enforce and confirm modes.
	snapTightEnforce := publish(&store, proto.AssistantWriteEnforce, true, []string{rootA})
	if d := checkShell(snapTightEnforce, wideKey); d.Action() != writeboundary.Deny {
		t.Fatalf("stale wide key bypassed tightened enforce policy: %+v", d)
	}
	if d := checkShell(snapTightEnforce, tightKey); d.Action() != writeboundary.Pass {
		t.Fatalf("fresh tightened key blocked shell: %+v", d)
	}
	snapTightConfirm := publish(&store, proto.AssistantWriteConfirm, true, []string{rootA})
	if d := checkShell(snapTightConfirm, wideKey); d.Action() != writeboundary.Confirm {
		t.Fatalf("stale wide key bypassed tightened confirm policy: %+v", d)
	}

	// Disabling OS sandbox or invalidating policy rejects any cached confinement key.
	snapNoOS := publish(&store, proto.AssistantWriteEnforce, false, []string{rootA})
	if d := checkShell(snapNoOS, tightKey); d.Action() != writeboundary.Deny {
		t.Fatalf("cached key bypassed non-OS-sandbox policy: %+v", d)
	}
	store.Invalidate()
	if d := checkShell(store.Snapshot(), tightKey); d.Action() != writeboundary.Deny || d.Reason() != "policy unknown" {
		t.Fatalf("cached key bypassed invalidated policy: %+v", d)
	}
}
