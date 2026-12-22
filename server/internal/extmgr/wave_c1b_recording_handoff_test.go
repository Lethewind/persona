package extmgr

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestWaveC1bRecordingHandoffSealed drives the real standard-builtin registration
// path (Manager.addStandardBuiltin) for the recording descriptor registered by
// the composition root (linked by modules_link_test.go). It proves the Wave C1b
// seal (Tracking #36339) survives into the extension registry: the recording
// built-in is registered but starts disabled, and neither the explicit
// owner-initiated nor the automatic built-in-to-market handoff is granted.
//
// The modules/all test pins the descriptor flags and the old recordinghost
// writer seam; this test pins the resulting registry policy.
func TestWaveC1bRecordingHandoffSealed(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	index := slices.IndexFunc(standards, func(desc builtinext.StandardExtension) bool {
		return desc.Subcommand == "recording"
	})
	if index < 0 {
		// Trimmed builds exclude internal/modules/all/recording.go; the trimmed
		// contract suite in internal/modules/all covers that absence.
		t.Skip("recording standard built-in absent from this build")
	}
	desc := standards[index]
	if desc.EnabledByDefault {
		t.Fatal("recording must stay default-off before the Wave C cutover")
	}
	if !desc.DisableBuiltinHandoff || desc.AutoHandoff {
		t.Fatalf("recording handoff flags changed: DisableBuiltinHandoff=%v AutoHandoff=%v",
			desc.DisableBuiltinHandoff, desc.AutoHandoff)
	}

	manager := newTestManagerWithModules(t, moduleswitch.Set{})
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := manager.addStandardBuiltin(registry, desc); err != nil {
		t.Fatalf("addStandardBuiltin(recording): %v", err)
	}

	installed := registry.Get("recording")
	if installed == nil {
		t.Fatal("recording built-in was not registered")
	}
	if installed.Record.Enabled {
		t.Fatal("recording built-in must start disabled")
	}
	if err := registry.CheckEnable(t.Context(), recordingExtensionID, true); !errors.Is(err, errRecordingCandidateOff) {
		t.Fatalf("enabling the candidate = %v, want the C5b hard-off reason", err)
	}
	if registry.CanHandoffBuiltin("recording") {
		t.Error("CanHandoffBuiltin(recording) must be false while the old recordinghost writer is the only live writer")
	}
	if registry.AutoBuiltinHandoffOptedIn("recording") {
		t.Error("AutoBuiltinHandoffOptedIn(recording) must be false")
	}
}

func TestRecordingRuntimeIgnoresEnabledStoredRow(t *testing.T) {
	if recordingRuntimeEnabled(recordingExtensionID, true) {
		t.Fatal("an enabled stored recording row must not enable the candidate before explicit cutover")
	}
	if !recordingRuntimeEnabled("mail", true) || recordingRuntimeEnabled("mail", false) {
		t.Fatal("the recording-only seal changed another extension's enabled state")
	}
}
