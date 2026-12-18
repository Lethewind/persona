//go:build !persona_without_recording && !persona_core_only

package all

import (
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/modules/recording"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// The recording module: its layer, which the assistant reaches through internal/recordinghost.
func init() {
	modules = append(modules, recording.Module{})
	recordinghost.Provide(recording.Module{}.Info().ID,
		func(h recordinghost.Host, knobs *recordinghost.Knobs) recordinghost.Layer {
			return recording.New(h, knobs)
		})

	// Transitional registration for the standalone recording standard extension
	// (Tracking #34719, PR-B2-3a). The extension ships its kbport store contract
	// and the Core kbdocadapt adapter first; the recording writers still live in
	// internal/modules/recording. It is bundled but off by default so the
	// installed extension is inert until the later Wave B PRs move the writers.
	// The existing recordinghost seam above is untouched and stays the active path.
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module:           "recording",
		Subcommand:       "recording",
		Summary:          "Run the recording standard extension",
		Manifest:         recordingext.Manifest,
		Run:              recordingext.Run,
		EnabledByDefault: false,
	})
}
