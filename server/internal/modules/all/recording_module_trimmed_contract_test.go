//go:build persona_without_recording || persona_core_only

package all

// Wave C1a compile-time contract for the trimmed builds. The recording module's composition-root registration
// (recording.go) is excluded by either tag, so the recordinghost port has no provider and Builtin() omits the module.
// These assertions run ONLY under -tags persona_without_recording or -tags persona_core_only; the matching full-build
// behavior is locked by the untagged and !persona_* suites. They pin the "built out == switched off" seam that Wave C
// relies on while moving the runtime into the standard extension.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// The recording module id must not be in the linked built-in list in either trimmed build.
func TestWaveC1aRecordingAbsentFromBuiltinUnderTrimTags(t *testing.T) {
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if slices.Contains(ids, recordinghost.ModuleID) {
		t.Fatalf("recording module linked under a trimmed build: %v", ids)
	}
}

// The host seam reports the module as not in this build and cannot construct a layer. This is the same false the
// runtime switch-off produces, so the assistant registers no recording business routes (Core KB read routes stay).
func TestWaveC1aRecordingHostSeamAbsentUnderTrimTags(t *testing.T) {
	set := moduleswitch.Set{}
	if recordinghost.InBuild(set) {
		t.Fatal("recordinghost.InBuild is true with no provider in a trimmed build")
	}
	if layer, ok := recordinghost.New(set, nil, nil); ok || layer != nil {
		t.Fatalf("recordinghost.New returned layer=%v ok=%v in a trimmed build", layer, ok)
	}
}
