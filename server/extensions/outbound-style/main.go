// Package outboundstyle's program wiring and built-in entry point.
//
//persona:layer application
package outboundstyle

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Manifest is the embedded extension manifest, shared by the standalone
// binary (cmd/outbound-style), the built-in subcommand (personad outbound-style)
// and the composition root's builtinext.RegisterStandard descriptor.
//
//go:embed manifest.json
var Manifest []byte

// Program wires the real style handler into the outbound namespace. The
// Methods literal keys are the contract's "prepare" and "observe" calls;
// For(extensionID) scopes them to this manifest's contribution id.
func Program() ext.Program {
	completer := &hubCompleter{}
	h := &styleHandler{stats: newStats(), composer: newEngineComposer(completer)}
	return ext.Program{
		ID:       extensionID,
		Version:  extensionVersion,
		Manifest: Manifest,
		// Init receives the hub handle; only then can the engine call
		// model.complete. Until then the completer fails open as unconfigured.
		Drain: completer.drain.Handler(),
		Init: func(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			completer.drain.Enable(init != nil && slices.Contains(init.Hub.Capabilities, wire.HubCapabilityExtensionDrain))
			completer.setHub(hub)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			ext.OutboundNamespace: ext.Methods{
				"prepare": ext.Method(h.Prepare),
				// Observe answers no result; ext.Method still expects a value.
				"observe": ext.Method(func(ctx context.Context, p wire.OutboundObserveParams) (ext.Empty, error) {
					return ext.Empty{}, h.Observe(ctx, p)
				}),
			}.For(extensionID),
		},
	}
}

// Run is the built-in subcommand entry (personad outbound-style). It serves the
// same program as the standalone binary; ext.Main also answers the manifest
// probe the host sends before spawning the process.
func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	if err := ext.Serve(ctx, os.Stdin, os.Stdout, Program()); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
