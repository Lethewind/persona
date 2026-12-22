// Command steam provides read-only Steam data to Persona.
package main

import (
	"context"
	_ "embed"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	extensionID = "steam"
	version     = "0.3.43"
	summaryID   = "steam-summary"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

type app struct {
	*steamData
	publicData    *steamPublicData
	discovery     *steamDiscovery
	collections   *collectionStore
	workspaceOnce sync.Once
	refs          workspaceRefs
	ai            steamAI
	images        *imageProxy
	now           func() time.Time
	locale        string
	triageRules   string
	dataDir       string
	work          cacheWork
	guides        *GuideStore
}

func (a *app) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func main() {
	a := &app{}
	defer a.work.Close()
	ext.Main(a.program(nil, time.Now))
}

func (a *app) program(client *http.Client, now func() time.Time) ext.Program {
	if now == nil {
		now = time.Now
	}
	if client == nil {
		client = steamHTTP(nil, httpTimeout)
	} else {
		client = steamHTTP(client.Transport, client.Timeout)
	}
	return ext.Program{
		ID: extensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg config
			if in.Config(&cfg) != nil {
				return nil, invalid("Invalid Steam configuration.")
			}
			if in.Active != nil && !slices.Contains(in.Active["connectors"], extensionID) {
				cfg.InboxEventsEnabled = false
			}
			dir := os.Getenv("PERSONA_EXTENSION_DATA_DIR")
			if dir == "" {
				dir = in.Info().DataDir
			}
			if dir == "" {
				dir = os.Getenv("PERSONA_EXTENSION_DATA")
			}
			a.work.init(ctx, hub.Invalidate)
			cache := cacheEnv{disk: newCacheDisk(dir, cfg.cacheLimit()), work: &a.work, now: now}
			a.dataDir = dir
			a.initWorkspace()
			a.steamData = newSteamData(cfg, in.Secrets[keyName], dir, client, cache)
			a.publicData = newSteamPublicData(a.client, cache)
			a.images = newImageProxy(client, now)
			a.images.disk, a.images.work = cache.disk, cache.work
			a.steamData.images = a.images
			a.publicStore.images = a.images
			a.now = now
			a.locale = in.Hub.Locale
			a.triageRules = pluginkit.TriageRules(in.InitializeParams.Config)
			a.discovery = nil
			if cfg.AllowsDiscoveryTools() {
				a.discovery = newSteamDiscovery(client, cache)
			}
			a.ai = initSteamAI(dir, in.Active, cfg.AllowsDiscoveryTools())
			a.steamData.startWishlistInbox(hub, textFor(a.locale))
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"connector": a.connector, "memory": a.memoryEntries},
		UI: map[string]ext.Page{
			extensionID: {Render: a.render, Action: a.action, Image: a.image},
			summaryID:   {Render: a.card, Image: a.image},
		},
	}
}
