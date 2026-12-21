// Package recordingext is the standalone recording standard extension.
//
// Wave B state (Tracking #34719): the extension owns the manifest, the stdio
// program entry point, the domain-neutral kbport.Store and sessionport.Port
// contracts, and the pure algorithm packages (echo, livealgo, materialalgo,
// minutesalgo, recapalgo). The Core side binds the store through
// server/internal/kb/kbdocadapt and the session port through
// server/internal/meetingsession/meetingsessionapp.PortAdapter. The runtime
// writers, the write-path cutover, the HTTP routes and the audio WebSocket
// still run in server/internal/modules/recording; moving them behind these
// ports is the Wave C runtime cutover. The extension remains registered
// default-off as a transitional builtin_standard until that migration lands.
//
// Wave C1b (Tracking #36339) makes the standalone binary (cmd/recording) and
// the built-in subcommand (personad recording) launch the exact same program
// through ext.Main: the manifest probe, the stdio handshake, the
// PERSONA_EXTENSION_SOCKET HTTP service and the stdin/SIGTERM/SIGINT drain are
// therefore byte- and behavior-identical in both forms. The HTTP surface is
// still minimal: the SDK answers the platform liveness probe GET /health on the
// socket (200; the hub's verdict is the status code alone, as for every other
// http standard extension), and every route the cutover has not opened returns
// an explicit JSON 404. No business route, RPC namespace, tool or permission
// is declared yet.
//
// The package is the extension composition root and its built-in subcommand
// entry. Run is an application-layer process entry; the protocol loop and the
// HTTP drain live in the SDK and the kb locking/recovery in Core.
//
//persona:layer application
package recordingext

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"os"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	extensionID      = "recording"
	extensionVersion = "0.1.0"
)

// Manifest is the embedded extension manifest, shared by the standalone binary
// (cmd/recording), the built-in subcommand (personad recording) and the
// composition root's builtinext.RegisterStandard descriptor.
//
//go:embed manifest.json
var Manifest []byte

// Program builds the recording extension program. Wave B ships the stdio
// handshake and the kbport/sessionport contracts plus the pure algorithm
// packages; it declares no RPC namespace or tool yet, so it adds no public
// contract ID. Wave C1b adds the runtime.http socket surface with only the
// SDK-owned /health probe and an explicit 404 for every not-yet-cut-over route.
// The manifest's single events/kb.changed subscription reuses the frozen
// "events" point and kb.read scope; the platform rejects a manifest with zero
// contributions (extension "contributes: nothing"), and the event handler and
// the runtime writers arrive with the Wave C cutover. The kbport.Store is
// bound host-side by server/internal/kb/kbdocadapt and the sessionport.Port by
// meetingsessionapp.PortAdapter.
func Program() ext.Program {
	return ext.Program{
		ID:       extensionID,
		Version:  extensionVersion,
		Manifest: Manifest,
		HTTP:     newHTTPHandler(),
	}
}

// newHTTPHandler is the minimal C1b socket surface. The SDK wraps this handler
// with its own GET /health route (the platform liveness probe; it writes "ok"
// and the hub judges the status code only), so /health is answered before this
// mux. Until a Wave C route is cut over, every other path is an explicit JSON
// 404 rather than a placeholder, a silent 200 or a business endpoint.
func newHTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"recording_http_not_cut_over"}`))
	})
	return mux
}

// manifestProbeRequested reports the standalone-shaped argv both entries use
// for the read-only probe: `recording manifest` and, after personad's dispatch
// normalizes the subcommand away, `personad recording manifest`.
func manifestProbeRequested() bool {
	return len(os.Args) > 1 && os.Args[1] == "manifest"
}

// Run is the built-in subcommand entry (personad recording). It serves the same
// program as the standalone binary by calling the same ext.Main path
// cmd/recording uses, so the two launch forms cannot drift in manifest bytes,
// handshake, HTTP or shutdown semantics. The manifest probe needs no socket;
// every other invocation with runtime.http enabled must have the hub-given
// PERSONA_EXTENSION_SOCKET, and a missing one is a clear error instead of a
// silent hang (ext.Main itself exits 2 with a diagnostic when it reaches the
// HTTP setup, but the built-in contract returns the error to personad's
// finish path).
func Run(_ context.Context, _ string) error {
	if !manifestProbeRequested() && ext.Env().Socket == "" {
		return errors.New("recording extension: PERSONA_EXTENSION_SOCKET is required when runtime.http is enabled")
	}
	ext.Main(Program())
	return nil
}
