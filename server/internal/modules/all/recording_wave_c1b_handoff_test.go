//go:build !persona_without_recording && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// TestWaveC1bRecordingHandoffSealed pins the Wave C1b cutover seal (Tracking
// #36339): the bundled recording standard extension is registered but stays
// default-off and cannot be taken over by a market package, manually or
// automatically, while the old recordinghost writer remains the active path.
//
// The runtime write-path cutover (Wave C5/C6) is what may lift these seals;
// until then any change that enables the extension or opens a handoff must
// update this test with the cutover evidence.
func TestWaveC1bRecordingHandoffSealed(t *testing.T) {
	set := moduleswitch.Set{} // zero set: every linked module on

	var desc builtinext.StandardExtension
	found := false
	for _, candidate := range builtinext.StandardExtensions(set) {
		if candidate.Subcommand == recordinghost.ModuleID {
			desc = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatal("recording standard extension is not registered in the full build")
	}
	if desc.EnabledByDefault {
		t.Error("recording standard extension must stay EnabledByDefault=false before the Wave C cutover")
	}
	if !desc.DisableBuiltinHandoff {
		t.Error("recording must keep DisableBuiltinHandoff=true so no market package can take the slot before cutover")
	}
	if desc.AutoHandoff {
		t.Error("recording must keep AutoHandoff=false")
	}

	// The old writer seam is still provided and the recording module is still
	// linked into the composition root: production traffic stays on it.
	if !recordinghost.InBuild(set) {
		t.Fatal("recordinghost.InBuild is false: the old recording writer seam is no longer provided")
	}
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Contains(ids, recordinghost.ModuleID) {
		t.Fatalf("recording module missing from the linked built-in modules: %v", ids)
	}
}
