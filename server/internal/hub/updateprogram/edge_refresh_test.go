package updateprogram

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
)

func TestConfirmedRefreshRequiresTheSameServingImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "update")
	binary := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(binary, []byte("v2"), 0700); err != nil {
		t.Fatal(err)
	}
	b := update.Build{Version: "v2", Number: 2, Commit: "new"}
	at := time.Now()
	proof := EdgeRefreshProof(b, at, binary)
	if proof == "" {
		t.Skip("parent start mark unavailable on this system")
	}
	status := hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto, Slot: "a", PID: os.Getpid(), Build: 2, Version: b.Version, Binary: binary, EdgeRefresh: true, EdgeReplaced: true, RecoveryGate: true}
	valid := func(m hubedge.Msg, s string) bool { return ResumeEdgeRefresh(dir, m, "a", b, at, s, binary) }
	if !valid(status, proof) {
		t.Fatal("a confirmed child on a legacy Edge could not resume")
	}
	if valid(status, "") || valid(status, EdgeRefreshProof(b, at.Add(time.Second), binary)) ||
		valid(status, refreshProof(b, at, binary, os.Getppid(), "reused-pid")) {
		t.Fatal("unbound confirmation was replayed")
	}
	for name, change := range map[string]func(*hubedge.Msg){
		"protocol":         func(m *hubedge.Msg) { m.Proto++ },
		"wrong reply":      func(m *hubedge.Msg) { m.T = "done" },
		"held":             func(m *hubedge.Msg) { m.Held = true },
		"external":         func(m *hubedge.Msg) { m.ExternalSlots = true },
		"pid":              func(m *hubedge.Msg) { m.PID++ },
		"slot":             func(m *hubedge.Msg) { m.Slot = "b" },
		"image":            func(m *hubedge.Msg) { m.Binary += ".old" },
		"version":          func(m *hubedge.Msg) { m.Version = "v1" },
		"build":            func(m *hubedge.Msg) { m.Build++ },
		"unsupported":      func(m *hubedge.Msg) { m.EdgeRefresh = false },
		"already current":  func(m *hubedge.Msg) { m.EdgeReplaced = false },
		"no recovery gate": func(m *hubedge.Msg) { m.RecoveryGate = false },
	} {
		t.Run(name, func(t *testing.T) {
			other := status
			change(&other)
			if valid(other, proof) {
				t.Fatal("resumed an unrelated slot")
			}
		})
	}
	for _, path := range []string{update.PendingPath(dir), update.PendingPath(dir) + ".watch", update.DevelopmentAdoptionPath(dir), update.RolledBackPath(dir)} {
		if err := update.Save(path, update.Pending{InstallComplete: true, ToBuild: b.Number}); err != nil {
			t.Fatal(err)
		}
		if valid(status, proof) {
			t.Errorf("resumed during recovery of %s", filepath.Base(path))
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(binary, []byte("v3"), 0700); err != nil {
		t.Fatal(err)
	}
	if valid(status, proof) {
		t.Fatal("resumed against a replaced program")
	}
}

func TestRefreshProofRequiresPositiveInputs(t *testing.T) {
	b := update.Build{Version: "v2", Number: 2}
	at := time.Now()
	path := filepath.Join(t.TempDir(), "p")
	if err := os.WriteFile(path, []byte("test"), 0700); err != nil {
		t.Fatal(err)
	}
	if refreshProof(b, at, path, 1, "") != "" || refreshProof(b, time.Time{}, path, 3, "parent") != "" || refreshProof(b, at, path+".absent", 3, "parent") != "" || refreshProof(update.Build{}, at, path, 3, "parent") != "" {
		t.Fatal("incomplete identity produced a refresh proof")
	}
}
