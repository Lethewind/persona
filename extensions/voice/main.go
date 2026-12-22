// Command voice is the realtime voice extension: full-duplex voice conversations with Persona in the apps, and meeting
// transcription on the hub, over the owner's GPT-Live-compatible realtime service. It is the official package of the
// hub's former built-in `voice` extension, with the same id, contributions, secrets and settings.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice"
	"github.com/nwverse/persona-extensions/pluginkit"
)

//go:embed persona-extension.json
var authorManifest []byte

// manifest is the runtime manifest: without the source-only tags, replaces and icon.
var manifest = pluginkit.PackagedManifest(authorManifest)

var version = func() string {
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	return m.Version
}()

func main() {
	if err := voice.Run(context.Background(), version, manifest); err != nil {
		fmt.Fprintln(os.Stderr, "voice:", err)
		os.Exit(2)
	}
}
