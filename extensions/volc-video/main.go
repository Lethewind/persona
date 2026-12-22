// Command volc-video is the Volcengine Ark Seedance video extension: it gives the assistant a video generation tool
// backed by the owner's Volcengine Ark API key, checks that key without spending quota, and keeps the recent tasks on
// its status page. It talks to the public Ark API only; the key comes from the hub, sealed there.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/volcvideo"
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
	if err := volcvideo.Run(context.Background(), version, manifest); err != nil {
		fmt.Fprintln(os.Stderr, "volc-video:", err)
		os.Exit(2)
	}
}
