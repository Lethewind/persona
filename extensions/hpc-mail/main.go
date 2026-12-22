// Command hpc-mail runs the read-only Persona HPC Mail connector extension.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

var version = func() string {
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	return m.Version
}()

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(version)
			return
		case "manifest": // handled by ext.Main
		default:
			fmt.Fprintln(os.Stderr, "usage: hpc-mail [version]: started by the Persona hub over stdin / stdout")
			os.Exit(2)
		}
	}
	log.SetFlags(0)
	ext.Main(newApp(false, nil).program())
}
