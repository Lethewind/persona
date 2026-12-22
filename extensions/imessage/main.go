// Command imessage is the official first-party Messages package for Persona (nwverse/persona#16271), developed
// on the stacked feat/16271-imessage-package branch before publication.
//
// The default command (no argument) is the hub connector program (slice T16271-E2): the hub starts the manifest's
// runtime.command and drives the extension JSON-lines protocol; it keeps the built-in Remote's status and words and
// reaches the picked Mac's reader through nodes.call. The `node` command is the Mac reader (slice T16271-E1): the
// node on the picked Mac starts this same darwin binary with args ["node"] as its imessage node program and reaches
// it through the extension protocol's `connector` namespace; it reads ~/Library/Messages/chat.db and the address book
// read-only through /usr/bin/sqlite3, writes nothing under its data directory and logs no content. The `manifest`
// argument is the SDK's manifest subcommand.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

// manifest is the runtime form of the authored manifest (source-only fields such as tags and icon are dropped), as
// in extensions/onepassword. The node program only needs its id and version; the hub reads the manifest from the
// installed package itself, and the hub program also answers the protocol's manifest RPC with these bytes.
var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (out struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func main() {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "node":
		ext.Main(nodeProgram())
	case len(os.Args) > 1 && os.Args[1] == "manifest":
		// ext.Main answers the manifest subcommand because hubProgram sets Program.Manifest.
		ext.Main(hubProgram())
	case len(os.Args) == 1:
		ext.Main(hubProgram())
	default:
		fmt.Fprintln(os.Stderr, "usage: imessage [node|manifest]")
		os.Exit(2)
	}
}
