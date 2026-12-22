// Command persona-cards is the persona-cards extension (人设, formerly the id persona): it drafts tone cards from the
// owner's own history ("to me" from what the owner said to Persona, "my voice" from the lines the owner typed to
// colleagues), previews them in a clean context, and asks the owner to confirm every save, binding change and rollback
// on the phone through the hub's tone-card proposals. It never edits a card silently: new evidence becomes a weekly
// proposal.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/app"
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
	if err := app.Run(context.Background(), version, manifest); err != nil {
		fmt.Fprintln(os.Stderr, "persona-cards:", err)
		os.Exit(2)
	}
}
