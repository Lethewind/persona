//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

func TestHubUpdateHideNoticePersistsAndBroadcasts(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	h.upd = newUpdater(h)
	h.build = update.Make("v1.0.0", update.Release, "202611260200", "https://github.com/nwverse/persona/releases/latest/download")
	h.version = h.build.Version
	app := wsApp(t, h)

	api := http.NewServeMux()
	h.upd.routes(api)
	call := func(method, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		path := "/api/v1/hub/update"
		if method == http.MethodPut {
			path = "/api/v1/hub/update/settings"
		}
		api.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		var raw map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &raw)
		return w.Code, raw
	}

	// Default is false and always present on the wire so clients know the Hub supports it.
	code, raw := call(http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("GET status = %d", code)
	}
	val, present := raw["hide_update_notice"]
	if !present || val != false {
		t.Fatalf("default hide_update_notice = %#v (present=%v), want false", val, present)
	}

	// Turning it on persists, does not disturb auto/auto_notice, and broadcasts the change.
	code, raw = call(http.MethodPut, `{"hide_update_notice":true}`)
	if code != http.StatusOK || raw["hide_update_notice"] != true || raw["auto"] != true || raw["auto_notice"] != true {
		t.Fatalf("enable hide_update_notice: code=%d raw=%v", code, raw)
	}
	ev := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if !ev.HideUpdateNotice {
		t.Fatalf("broadcast hub_update did not include hide_update_notice=true: %+v", ev)
	}

	// Omitting or sending null preserves the saved choice.
	code, raw = call(http.MethodPut, `{"auto":false,"hide_update_notice":null}`)
	if code != http.StatusOK || raw["hide_update_notice"] != true || raw["auto"] != false {
		t.Fatalf("omit/null hide_update_notice should preserve true: code=%d raw=%v", code, raw)
	}

	// A fresh updater loading from storage sees the persisted setting.
	reloaded := newUpdater(h)
	if err := reloaded.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reloaded.view().HideUpdateNotice {
		t.Fatalf("reloaded updater lost hide_update_notice=true")
	}

	// Turning it back off updates storage and broadcasts false.
	code, raw = call(http.MethodPut, `{"hide_update_notice":false}`)
	if code != http.StatusOK || raw["hide_update_notice"] != false {
		t.Fatalf("disable hide_update_notice: code=%d raw=%v", code, raw)
	}
	ev = testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if ev.HideUpdateNotice {
		t.Fatalf("broadcast hub_update did not include hide_update_notice=false: %+v", ev)
	}
}

func TestHubUpdateHideNoticeAvailableAcrossChannels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel string
		source  string
	}{
		{name: "docker", channel: update.Docker},
		{name: "dev", channel: update.Dev},
		{name: "web-dev", channel: update.Release, source: "web-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.upd = newUpdater(h)
			h.build = update.Make("v1.0.0", tc.channel, "202611260200", "https://example.com/dl")
			h.version = h.build.Version
			if tc.source != "" {
				h.upd.settings.Source = tc.source
			}
			h.upd.settings.HideUpdateNotice = true
			h.upd.loaded = true

			v := h.upd.view()
			if !v.HideUpdateNotice {
				t.Fatalf("%s view dropped HideUpdateNotice", tc.name)
			}
			pub := publicUpdateView(v, i18n.En)
			if !pub.HideUpdateNotice {
				t.Fatalf("%s publicUpdateView dropped HideUpdateNotice", tc.name)
			}
		})
	}
}

func TestHubUpdateHideNoticeFailedWriteRollsBack(t *testing.T) {
	u, st, _ := updaterWithStoredSettings(t)
	u.h.build = update.Make("v1-202611021500", update.Release, "202611021500", "https://example.com/dl")
	st.writeErr = errors.New("database unavailable")
	mux := http.NewServeMux()
	u.routes(mux)
	w := httptest.NewRecorder()
	logRequests(u.h, mux).ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/hub/update/settings", strings.NewReader(`{"hide_update_notice":true}`)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed write: status = %d, body = %s", w.Code, w.Body.String())
	}
	if u.settings.HideUpdateNotice || u.view().HideUpdateNotice {
		t.Fatalf("unsaved hide_update_notice leaked into memory/view")
	}
}
