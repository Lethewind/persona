package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// addAvailabilityMachine registers a machine whose node.info is exactly the given fields under a fresh manager.
func addAvailabilityMachine(t *testing.T, h *Manager, id string, info proto.NodeInfo) *Machine {
	t.Helper()
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.mu.Lock()
	m.info = info
	m.mu.Unlock()
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	return m
}

// A configured machine whose record is missing or whose node.info has not arrived (hub restart / offline) is
// capability-unknown and must keep the hub-global tool surface; only confirmed trimmed Macs hide it.
func TestBuiltinProgramAvailableUnknownKept(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Set{})

	// Configured id with no loaded record yet.
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"not-loaded"}) {
		t.Fatal("a missing configured machine must be treated as capability-unknown (available)")
	}

	// Record present but node.info/OS not reported yet.
	addAvailabilityMachine(t, h, "restarting", proto.NodeInfo{})
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"restarting"}) {
		t.Fatal("a configured machine with empty OS must be treated as capability-unknown (available)")
	}

	// A legacy Mac with no program list keeps the call-based availability path.
	addAvailabilityMachine(t, h, "legacy-mac", proto.NodeInfo{OS: "darwin"})
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"legacy-mac"}) {
		t.Fatal("a legacy Mac with an empty program list must stay available")
	}

	// A modern Mac with an authoritative empty list trims the program.
	addAvailabilityMachine(t, h, "trimmed-empty", proto.NodeInfo{OS: "darwin", BuiltinHandoffs: []string{"imessage"}})
	if h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"trimmed-empty"}) {
		t.Fatal("a modern Mac with an authoritative empty program list must count as trimmed")
	}

	// A modern Mac with a non-empty list omitting the program trims it.
	addAvailabilityMachine(t, h, "trimmed-list", proto.NodeInfo{OS: "darwin", BuiltinPrograms: []string{"imessage"}, BuiltinHandoffs: []string{"imessage"}})
	if h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"trimmed-list"}) {
		t.Fatal("a modern Mac whose non-empty list omits cua must count as trimmed")
	}

	// A modern Mac that advertises the program is capable.
	addAvailabilityMachine(t, h, "capable", proto.NodeInfo{OS: "darwin", BuiltinPrograms: []string{cuaExtensionID}, BuiltinHandoffs: []string{"imessage"}})
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"capable"}) {
		t.Fatal("a Mac advertising cua must be available")
	}

	// One trimmed Mac plus one not-yet-known Mac keeps the surface (the unknown one is no evidence of absence).
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"trimmed-empty", "restarting"}) {
		t.Fatal("an unknown configured Mac alongside a trimmed one must keep the tools")
	}
	// Every confirmed Mac trims: hide.
	if h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"trimmed-empty", "trimmed-list"}) {
		t.Fatal("when every confirmed Mac trims cua the tools must be hidden")
	}
}

// After a hub restart the configured Mac is selected but its node.info has not been reported yet. The global browser
// and computer tools must survive until the node arrives (the P2#2 regression), while an all-trimmed fleet hides
// them.
func TestConfiguredToolsSurvivePendingNodeInfoAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		info      proto.NodeInfo
		wantTools bool
	}{
		{"pending info keeps tools", proto.NodeInfo{}, true},
		{"legacy empty list keeps tools", proto.NodeInfo{OS: "darwin"}, true},
		{"modern authoritative empty list hides tools", proto.NodeInfo{OS: "darwin", BuiltinHandoffs: []string{"imessage"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManagerWithModules(t, moduleswitch.Set{})
			h.store = newExtensionStore()
			startTestExtensions(t, h)
			ctx := context.Background()
			for _, id := range []string{egoExtensionID, cuaExtensionID} {
				if err := h.extensions.reg.SetEnabled(ctx, id, true, "test"); err != nil {
					t.Fatal(err)
				}
				if err := h.extensions.reg.SetConfig(ctx, id, json.RawMessage(`{"machines":["mac"]}`), "test"); err != nil {
					t.Fatal(err)
				}
			}
			addAvailabilityMachine(t, h, "mac", tc.info)

			if got := h.browserTools() != nil; got != tc.wantTools {
				t.Errorf("browserTools present=%v, want %v", got, tc.wantTools)
			}
			if got := h.computerTools() != nil; got != tc.wantTools {
				t.Errorf("computerTools present=%v, want %v", got, tc.wantTools)
			}
		})
	}
}

// builtinProgramAvailableOnConfigured reads supported OS platforms neutrally from each extension's manifest schema
// (node.machines -> x-os) rather than hardcoding specific extension IDs in the generic registry.
func TestBuiltinProgramAvailableUsesManifestPlatforms(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Set{})
	h.store = newExtensionStore()
	startTestExtensions(t, h)

	addTestBuiltin := func(id string, xos string) {
		t.Helper()
		m := &extension.Manifest{
			ManifestVersion: extension.ManifestVersion,
			ID:              id,
			Name:            id,
			Version:         "1.0.0",
			Configuration:   json.RawMessage(`{"type":"object","properties":{"machines":{"type":"array","items":{"type":"string","format":"machine","x-os":` + xos + `},"uniqueItems":true}}}`),
			Node:            builtinNode("machines"),
		}
		if err := h.extensions.reg.AddBuiltin(m, "", false); err != nil {
			t.Fatalf("AddBuiltin(%s): %v", id, err)
		}
	}
	addTestBuiltin("demo-linux-only", `["linux"]`)
	addTestBuiltin("demo-cross-platform", `["darwin","linux"]`)
	addTestBuiltin("demo-darwin-only", `["darwin"]`)

	addAvailabilityMachine(t, h, "linux-box", proto.NodeInfo{
		OS:              "linux",
		BuiltinPrograms: []string{"demo-linux-only", "demo-cross-platform", "demo-darwin-only"},
		BuiltinHandoffs: []string{"imessage"},
	})
	addAvailabilityMachine(t, h, "mac-box", proto.NodeInfo{
		OS:              "darwin",
		BuiltinPrograms: []string{"demo-linux-only", "demo-cross-platform", "demo-darwin-only"},
		BuiltinHandoffs: []string{"imessage"},
	})
	addAvailabilityMachine(t, h, "win-box", proto.NodeInfo{
		OS:              "windows",
		BuiltinPrograms: []string{"demo-linux-only", "demo-cross-platform", "demo-darwin-only"},
		BuiltinHandoffs: []string{"imessage"},
	})

	if !h.builtinProgramAvailableOnConfigured("demo-linux-only", []string{"linux-box"}) {
		t.Fatal("linux-only manifest program must be available on linux")
	}
	if h.builtinProgramAvailableOnConfigured("demo-linux-only", []string{"mac-box"}) {
		t.Fatal("linux-only manifest program must not match darwin")
	}
	if !h.builtinProgramAvailableOnConfigured("demo-cross-platform", []string{"linux-box"}) ||
		!h.builtinProgramAvailableOnConfigured("demo-cross-platform", []string{"mac-box"}) {
		t.Fatal("cross-platform manifest program must be available on both darwin and linux")
	}
	if h.builtinProgramAvailableOnConfigured("demo-cross-platform", []string{"win-box"}) {
		t.Fatal("cross-platform manifest program must not match undeclared windows")
	}
	if h.builtinProgramAvailableOnConfigured("demo-darwin-only", []string{"linux-box"}) {
		t.Fatal("darwin-only manifest program must not match linux")
	}
	if !h.builtinProgramAvailableOnConfigured("demo-darwin-only", []string{"mac-box"}) {
		t.Fatal("darwin-only manifest program must match darwin")
	}
	// Unregistered program safely falls back to darwin-only.
	if h.builtinProgramAvailableOnConfigured("unregistered-program", []string{"linux-box"}) {
		t.Fatal("unregistered program must fall back to darwin-only and ignore linux")
	}
}
