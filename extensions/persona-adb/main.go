// Command persona-adb is the direct-ADB Persona extension.
//
// The default command is the hub connector program: it serves personaadb_*
// tools and forwards every device operation to the configured LAN Persona
// node through hub.nodes.call. The same binary runs as the node program with
// the "node" argument (the hub manifest's node.args), where it execs the
// local adb binary on a Mac/Linux machine that shares the phone's LAN.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

// packagedManifest strips source-only fields before serving the protocol.
func packagedManifest(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		panic("invalid embedded manifest")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			panic(fmt.Errorf("invalid manifest key: %w", err))
		}
		key := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			panic(fmt.Errorf("invalid manifest value %s: %w", key, err))
		}
		fields[key] = val
	}
	if _, err := dec.Token(); err != nil {
		panic(fmt.Errorf("invalid manifest end: %w", err))
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return out
}

var manifest = packagedManifest(authorManifest)

var about = func() struct {
	ID      string `json:"id"`
	Version string `json:"version"`
} {
	var a struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &a); err != nil {
		panic(err)
	}
	return a
}()

func main() {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "node":
		ext.Main(nodeProgram())
	case len(os.Args) > 1 && os.Args[1] == "manifest":
		ext.Main(hubProgram())
	default:
		ext.Main(hubProgram())
	}
}
