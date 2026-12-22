package main

// The Mac reader program of the official imessage package (#16271, slice T16271-E1). The Persona node starts it
// from the manifest's node.command (darwin amd64/arm64, args ["node"]) on a Mac whose node announces
// builtin_handoffs ["imessage"]; while this program runs with a live lease, the node's plugin.node.call
// {id: imessage} and the legacy direct connector.* calls go to it instead of the node's built-in reader. It is a
// child of the node process, so the node's existing Full Disk Access attribution covers it (TCC responsible-process
// inheritance); the node passes PERSONA_NODE_VIA and PERSONA_NODE_PRIVACY_PROGRAM so the permission guide names the
// same program the built-in reader named.
//
// The handler is a thin adapter over internal/imessage.Serve, which is the built-in reader's dispatch ported
// verbatim. The extension SDK cuts the namespace off the method before calling a Namespaces handler ("list" for
// "connector.list"), so the full connector-protocol name is re-added here: the wire to the Mac is identical for
// the built-in and the package. This program never logs: the reader captures sqlite3's stderr and every failure is
// returned as a coded protocol error.

import (
	"context"
	"encoding/json"
	"runtime"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona/sdk/go/ext"
)

// nodeProgram is the ext program the `imessage node` command serves. The Reader is built once (its contact cache
// refreshes itself); mac is the build's target OS, which is darwin for the shipped node binaries.
func nodeProgram() ext.Program {
	reader := imessage.NewReader()
	return ext.Program{
		ID:      about.ID,
		Version: about.Version,
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return imessage.Serve(ctx, reader, runtime.GOOS == "darwin", "connector."+method, params)
			},
		},
	}
}
