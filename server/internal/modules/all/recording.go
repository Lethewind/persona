//go:build !persona_without_recording && !persona_core_only

package all

import (
	recordingext "github.com/nwverse/persona/server/extensions/recording"
	recordingkbport "github.com/nwverse/persona/server/extensions/recording/kbport"
	recordingsessionport "github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modules/recording"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Compile-time binding of the Core kbdocadapt forwarder to the recording
// extension's narrow store port. kbdocadapt lives in Core and must not import
// the extension port, so the composition root asserts the structural match
// (Wave B2-3a.5, Tracking #34719).
var _ recordingkbport.Store = (*kbdocadapt.Adapter)(nil)

// Compile-time binding of the recordingwire-side domain-neutral port to the
// extension kbport.Store. Both are the same eight-method surface (Commit,
// UpdateBook, PutAsset, GetAsset, ReadSnapshot, ReadPart, ReadBook, List) and
// the Core adapter satisfies it too (Wave B2-5, Tracking #34719): the
// recording module consumes core.KBDoc() directly as recordingkbport.Store.
var _ recordingkbport.Store = (recordingwire.KBDocStore)(nil)
var _ recordingwire.KBDocStore = (*kbdocadapt.Adapter)(nil)

// Compile-time binding of the resident meeting-session service's scalar adapter
// to the recording extension's domain-neutral session port (Wave B3, S2,
// PR-B3-6). The adapter lives in meetingsessionapp (the adapter layer cannot
// import application and application already imports the adapt mapping), uses
// only basic types and never imports the extension; this root is the one place
// the structural match is asserted.
var _ recordingsessionport.Port = (*meetingsessionapp.PortAdapter)(nil)

// The recording module: its layer, which the assistant reaches through internal/recordinghost.
func init() {
	modules = append(modules, recording.Module{})
	recordinghost.Provide(recording.Module{}.Info().ID,
		func(h recordinghost.Host, knobs *recordinghost.Knobs) recordinghost.Layer {
			return recording.New(h, knobs)
		})

	// Transitional registration for the standalone recording standard extension
	// (Tracking #34719, Wave B; Wave C1b #36339 unifies its launch entry). Wave B
	// landed the extension's kbport/sessionport contracts and its pure algorithm
	// packages, with the Core kbdocadapt and meetingsessionapp.PortAdapter binding
	// them; the runtime writers, the write-path cutover, HTTP routes and the
	// audio WebSocket still run in internal/modules/recording. The extension stays
	// bundled but off by default until the Wave C runtime cutover moves those
	// paths. DisableBuiltinHandoff additionally seals both the explicit
	// owner-initiated and the automatic built-in-to-market handoff before the C5/C6
	// cutover and bridge evidence land: no market package may take over the
	// recording slot while the old recordinghost writer is still the only live
	// writer. AutoHandoff stays false. The existing recordinghost seam above is
	// untouched and remains the active path.
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module:                "recording",
		Subcommand:            "recording",
		Summary:               "Run the recording standard extension",
		Manifest:              recordingext.Manifest,
		Run:                   recordingext.Run,
		EnabledByDefault:      false,
		DisableBuiltinHandoff: true,
		AutoHandoff:           false,
	})
}
