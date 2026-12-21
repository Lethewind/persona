package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// movedHub is upgradeHub with example-ui 1.0.0 (publisher Example) installed from market mid, which then drops it, and
// the official market, signed with its pinned key, listing example-ui at version from publisher.
func movedHub(t *testing.T, version, publisher string) (h *Manager, mux http.Handler, phone string, mk *upgradeMarket, mid, official string) {
	t.Helper()
	ctx := context.Background()
	h, mux, phone, mk, _, mid = upgradeHubWith(t, func(m map[string]any) { m["publisher"] = "Example" })
	mk.mu.Lock()
	mk.index = marketIndex(t, "Example plugins")
	mk.mu.Unlock()
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}

	dir := uiPackage(t)
	editManifest(t, dir, func(m map[string]any) { m["publisher"] = publisher })
	setUIVersion(t, dir, version)
	pkg := tarDir(t, dir)
	asset := "example-ui-" + version + ".tar.gz"
	gh := &fakeGitHub{release: "v1", files: map[string][]byte{}, assets: map[string][]byte{asset: pkg}}
	srv := httptest.NewTLSServer(gh)
	t.Cleanup(srv.Close)
	h.extensions.markets.githubAPI = srv.URL // its TLS certificate is the one mk's client already trusts
	key := newMarketKey(t)
	ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Example 扩展", "signing_key": key.text,
		"extensions": []any{marketEntry(t, dir, "release:v1/"+asset, pkg)}})
	gh.files[extension.IndexFile] = key.sign(ix)
	useOfficialMarket(t, "github:example/plugins", key.text)
	code, out := call(t, mux, "POST", "/api/v1/extensions/-/markets", phone, `{"spec": "github:example/plugins"}`)
	if code != 200 {
		t.Fatalf("official market: %d %v", code, out)
	}
	return h, mux, phone, mk, mid, out["id"].(string)
}

// An extension its market dropped after it moved to the official market (#36381): the official version is offered for
// the owner to confirm, never installed by itself; confirming it moves the installation to the official market.
func TestExtensionMovedToOfficialMarketIsOfferedForConfirmation(t *testing.T) {
	h, mux, phone, _, mid, official := movedHub(t, "1.1.0", "Example")
	ctx := context.Background()
	u := h.extensionUpgrades()
	moved := i18n.T(h.userLang(), "hub-extension_autoupgrade.moved_to_official")

	up := upgradeOf(t, mux, phone)
	if up == nil || up["market"] != official || up["moved_from"] != mid || up["to"] != "1.1.0" || up["state"] != upgradeNeedsConsent || up["detail"] != moved {
		t.Fatalf("moved candidate: %v (official %s, source %s)", up, official, mid)
	}
	code, d := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", phone, "")
	if du, _ := d["upgrade"].(map[string]any); code != 200 || du["moved_from"] != mid || d["market"] != mid || d["auto_upgrade_paused"] != nil {
		t.Fatalf("detail: %d market %v, paused %v, upgrade %v", code, d["market"], d["auto_upgrade_paused"], d["upgrade"])
	}

	// Never installed by itself, even with both switches on; the owner is told once.
	key := h.extensions.reg.Get("example-ui").Record.StorageKey()
	u.upgrade(ctx)
	u.upgrade(ctx)
	if v := installedVersion(h); v != "1.0.0" {
		t.Fatalf("installed a moved version by itself: %s", v)
	}
	u.mu.Lock()
	told, note := u.settings.Notified[key], u.settings.Last[key]
	u.mu.Unlock()
	if told != "1.1.0" || note.Kind != upgradeNeedsConsent || note.Detail != moved {
		t.Fatalf("owner not told of the move: notified %q, note %+v", told, note)
	}

	// With its auto-upgrade off it is still shown, with why.
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/example-ui/-/auto-upgrade", phone, `{"auto": false}`); code != 200 {
		t.Fatalf("auto-upgrade off: %d %v", code, out)
	}
	if up := upgradeOf(t, mux, phone); up == nil || up["state"] != upgradeOff || up["moved_from"] != mid || up["detail"] != moved {
		t.Fatalf("moved candidate with auto-upgrade off: %v", up)
	}
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/example-ui/-/auto-upgrade", phone, `{"auto": true}`); code != 200 {
		t.Fatalf("auto-upgrade on: %d %v", code, out)
	}

	// Confirming it goes through the official market's preview and upgrade, as on its card in the market.
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone, fmt.Sprintf(`{"market": %q, "extension": "example-ui"}`, official))
	if code != 200 || pv["upgrade"] != true {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if code, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/upgrade", phone, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("upgrade: %d %v", code, out)
	}
	if p := h.extensions.reg.Get("example-ui"); p.Record.Version != "1.1.0" || p.Record.Origin != extension.MarketOrigin(official, "example-ui") {
		t.Fatalf("after the upgrade: version %s, origin %s", p.Record.Version, p.Record.Origin)
	}
	if up := upgradeOf(t, mux, phone); up != nil {
		t.Fatalf("still offered after the upgrade: %v", up)
	}
	u.upgrade(ctx)
	u.mu.Lock()
	_, stale := u.settings.Last[key]
	u.mu.Unlock()
	if stale {
		t.Fatal("the consent note outlived the upgrade")
	}
}

// Only the official market, with the same publisher, counts as where an extension moved; its market dropping it is
// not enough, and a removed market stays paused.
func TestExtensionMovedToOfficialMarketNeedsTheSamePublisherAndItsMarket(t *testing.T) {
	t.Run("another publisher", func(t *testing.T) {
		_, mux, phone, _, _, _ := movedHub(t, "1.1.0", "Someone Else")
		if up := upgradeOf(t, mux, phone); up != nil {
			t.Fatalf("offered another publisher's extension: %v", up)
		}
	})
	t.Run("still in its market", func(t *testing.T) {
		h, mux, phone, mk, mid, _ := movedHub(t, "1.1.0", "Example")
		dir := uiPackage(t)
		editManifest(t, dir, func(m map[string]any) { m["publisher"] = "Example" })
		mk.publish(dir)
		if _, err := h.marketRead(context.Background(), mid); err != nil {
			t.Fatal(err)
		}
		if up := upgradeOf(t, mux, phone); up != nil {
			t.Fatalf("offered the official version while its own market still lists it: %v", up)
		}
	})
	t.Run("not newer", func(t *testing.T) {
		_, mux, phone, _, _, _ := movedHub(t, "1.0.0", "Example")
		if up := upgradeOf(t, mux, phone); up != nil {
			t.Fatalf("offered the same version: %v", up)
		}
	})
	t.Run("its market removed", func(t *testing.T) {
		_, mux, phone, _, mid, _ := movedHub(t, "1.1.0", "Example")
		if code, out := call(t, mux, "DELETE", "/api/v1/extensions/-/markets/"+mid, phone, ""); code != 200 {
			t.Fatalf("remove: %d %v", code, out)
		}
		code, d := call(t, mux, "GET", "/api/v1/extensions/example-ui/-/", phone, "")
		if code != 200 || d["auto_upgrade_paused"] != autoUpgradePausedMarketRemoved || d["upgrade"] != nil {
			t.Fatalf("removed market: %d paused %v, upgrade %v", code, d["auto_upgrade_paused"], d["upgrade"])
		}
	})
	t.Run("an unofficial market", func(t *testing.T) {
		h, mux, phone, mk, _, mid := upgradeHubWith(t, func(m map[string]any) { m["publisher"] = "Example" })
		mk.mu.Lock()
		mk.index = marketIndex(t, "Example plugins")
		mk.mu.Unlock()
		if _, err := h.marketRead(context.Background(), mid); err != nil {
			t.Fatal(err)
		}
		other := newUpgradeMarket(t)
		dir := uiPackage(t)
		editManifest(t, dir, func(m map[string]any) { m["publisher"] = "Example" })
		setUIVersion(t, dir, "1.1.0")
		other.publish(dir)
		if code, out := call(t, mux, "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec": %q}`, other.srv.URL+"/plugins/")); code != 200 {
			t.Fatalf("other market: %d %v", code, out)
		}
		if up := upgradeOf(t, mux, phone); up != nil {
			t.Fatalf("offered a version from a market that is not the official one: %v", up)
		}
	})
}
