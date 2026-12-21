package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/captureshost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestCapturesSeamFollowsTheSwitch is the explicit captureshost companion to TestEverySeamFollowsTheSwitch: it names
// the seam the quick-capture module fills and checks it with no exemption. In a build that includes captures (the
// default), the real provider registered by captures.go is on for the zero Set, off for moduleswitch.Off("captures")
// and still on when other modules are off; the Core's captureshost.New then returns (nil, false), so the root binds
// no POST route and starts no sort loop while the read plane stays up. In a trimmed build
// (persona_without_captures / persona_core_only) no provider is registered at all and every Set is absent.
func TestCapturesSeamFollowsTheSwitch(t *testing.T) {
	if captureshost.ModuleID != "captures" {
		t.Fatalf("ModuleID = %q, want captures", captureshost.ModuleID)
	}

	var seam *moduleswitch.Seam
	for _, s := range moduleswitch.Seams() {
		if s.Port == "captureshost" {
			if seam != nil {
				t.Fatalf("captureshost seam registered twice: %+v and %+v", *seam, s)
			}
			s := s
			seam = &s
		}
	}

	if !captureshost.Available() {
		// Trimmed build: the composition root's captures.go is compiled out, so the seam must not exist and the port
		// hands out nothing for any Set, exactly as a build without the module.
		if seam != nil {
			t.Fatalf("captureshost seam registered in a trimmed build: %+v", *seam)
		}
		if captureshost.InBuild(moduleswitch.Set{}) {
			t.Fatal("captureshost is in build with the zero Set in a trimmed build")
		}
		if l, ok := captureshost.New(moduleswitch.Set{}, nil); ok || l != nil {
			t.Fatalf("captureshost.New(zero) = (%v, %v), want (nil, false) in a trimmed build", l, ok)
		}
		return
	}

	if seam == nil {
		t.Fatal("captureshost.Available() is true but the seam registry has no captureshost seam")
	}
	if seam.Module != "captures" {
		t.Fatalf("captureshost seam module = %q, want captures", seam.Module)
	}

	// Default build, every module on.
	on := moduleswitch.Set{}
	if !captureshost.InBuild(on) || !seam.Present(on) {
		t.Fatal("captureshost must be present with the default switch set")
	}

	// Run-time switch off: absent exactly as a build without the module. New fails before constructing the layer, so a
	// nil Host is safe and the root's capturesMod stays nil.
	off := moduleswitch.Off("captures")
	if captureshost.InBuild(off) || seam.Present(off) {
		t.Fatal("captureshost must be off when captures is switched off")
	}
	if l, ok := captureshost.New(off, nil); ok || l != nil {
		t.Fatalf("captureshost.New(off) = (%v, %v), want (nil, false)", l, ok)
	}

	// Switching other modules off must not affect captures.
	othersOff := moduleswitch.Off("health", "recording")
	if !captureshost.InBuild(othersOff) || !seam.Present(othersOff) {
		t.Fatal("captureshost must stay on when only other modules are off")
	}
}
