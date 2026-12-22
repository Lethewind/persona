//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestWebDevelopmentBuildChecksReleaseAndBeta(t *testing.T) {
	for _, tc := range []struct {
		source, url, version string
	}{
		{update.ChannelStable, "https://github.com/nwverse/persona/releases/latest/download", "0.7.0"},
		{update.ChannelBeta, "https://github.com/nwverse/persona/releases/download/beta-channel", "0.8.0-beta.1"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			h := newTestHub(t)
			h.version = "web-dev-fixture"
			h.build = update.Make(h.version, update.Release, "202611171200", "")
			h.upd.settings.Source = "web-dev"
			manifest := update.Manifest{
				Version: tc.version, Build: 202611161200, Channel: tc.source, Edition: h.build.Edition.Marker(),
				Files: map[string]update.File{"linux-amd64": {Name: "personad-linux-amd64.gz"}},
			}
			data, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			h.upd.client = &http.Client{Transport: updateLoopTransport(func(r *http.Request) (*http.Response, error) {
				if want := tc.url + "/" + update.FeedName(h.build.Edition); r.Method != http.MethodGet || r.URL.String() != want {
					t.Errorf("feed request = %s %s, want GET %s", r.Method, r.URL, want)
					return nil, http.ErrNotSupported
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})}
			handler := h.routes()
			call := func(method, path, body string) updateView {
				t.Helper()
				w := securityRequest(handler, method, path, h.cfg.Token, body, "127.0.0.1:1", false)
				var view updateView
				if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != http.StatusOK || err != nil {
					t.Fatalf("%s %s: %d %s (%v)", method, path, w.Code, w.Body, err)
				}
				if !view.CanUpdate || view.Source != tc.source || view.UpdateURL != tc.url || view.UpdateFrom != "build" {
					t.Fatalf("%s %s: unexpected update view: %+v", method, path, view)
				}
				return view
			}
			call(http.MethodPut, "/api/v1/hub/update/settings", `{"source":"`+tc.source+`"}`)
			if view := call(http.MethodPost, "/api/v1/hub/update/check", `{"preview":true}`); view.Latest == nil || view.Latest.Version != tc.version || view.Latest.Newer {
				t.Fatalf("an older release should be visible without being offered as an update: %+v", view.Latest)
			}
		})
	}
}

func TestBetaSettingsPersistAndInvalidateTheOtherChannel(t *testing.T) {
	h := newTestHub(t)
	h.build = update.Make("v1", update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.store = &settingsStore{vals: map[string][]byte{}}
	h.upd.release = &update.Published{Manifest: &update.Manifest{Version: "0.7.0", Build: 1}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(body string) (int, updateView) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/hub/update/settings", strings.NewReader(body))
		req.RemoteAddr = net.JoinHostPort(netip.MustParseAddr("127.0.0.1").String(), "1")
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		var view updateView
		_ = json.Unmarshal(w.Body.Bytes(), &view)
		return w.Code, view
	}
	code, view := call(`{"source":"beta"}`)
	if code != http.StatusOK || view.Source != update.ChannelBeta || !strings.HasSuffix(view.UpdateURL, "/releases/download/beta-channel") {
		t.Fatalf("beta selection: %d %+v", code, view)
	}
	if h.upd.release != nil {
		t.Fatal("kept the stable candidate after choosing beta")
	}
	var saved updateSettings
	if _, err := h.store.Setting(context.Background(), updateSettingsKey, &saved); err != nil || saved.Source != update.ChannelBeta {
		t.Fatalf("persisted selection: %+v, %v", saved, err)
	}
	if got := h.androidUpdateDir(); !strings.HasSuffix(got, "apps/android/beta") {
		t.Fatalf("Android beta cache: %q", got)
	}
	h.upd.release = &update.Published{Manifest: &update.Manifest{Version: "0.7.0-beta.1", Build: 2}}
	if code, view = call(`{"source":"release"}`); code != http.StatusOK || view.Source != "release" || !strings.HasSuffix(view.UpdateURL, "/releases/latest/download") {
		t.Fatalf("stable rollback: %d %+v", code, view)
	}
	if h.upd.release != nil || h.androidUpdateDir() == "" || strings.HasSuffix(h.androidUpdateDir(), "/beta") {
		t.Fatal("kept beta state after returning to stable")
	}
}

func TestBetaInstallSourcePinsTheSelectedImmutableTag(t *testing.T) {
	h := newTestHub(t)
	h.build = update.Make("v1", update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.upd.settings.Source = update.ChannelBeta
	m := &update.Manifest{Version: "0.7.0-beta.1", Channel: update.ChannelBeta}
	source, err := h.upd.installSource(m)
	if err != nil || source.url != "https://github.com/nwverse/persona/releases/download/v0.7.0-beta.1" {
		t.Fatalf("beta install source %q, %v", source.url, err)
	}
	if _, err := h.upd.installSource(&update.Manifest{Version: "0.7.0"}); err == nil {
		t.Fatal("accepted a stable manifest for a beta install")
	}
}

func TestBetaSettingsRejectCustomSourcesAndBusySwitches(t *testing.T) {
	for _, custom := range []string{"file:///private/releases", "https://mirror.example.com/dl"} {
		h := newTestHub(t)
		h.build = update.Make("v1", update.Release, "202611171200", custom)
		srv := httptest.NewServer(h.routes())
		req := httptest.NewRequest(http.MethodPut, "/api/v1/hub/update/settings", strings.NewReader(`{"source":"beta"}`))
		req.RemoteAddr = net.JoinHostPort(netip.MustParseAddr("127.0.0.1").String(), "1")
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		srv.Close()
		if w.Code != http.StatusConflict || h.upd.settings.Source == update.ChannelBeta {
			t.Fatalf("custom source %s: %d", custom, w.Code)
		}
	}
	h := newTestHub(t)
	h.build = update.Make("v1", update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.upd.settings.Source, h.upd.running = update.ChannelBeta, true
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/hub/update/settings", strings.NewReader(`{"source":"release"}`))
	req.RemoteAddr = net.JoinHostPort(netip.MustParseAddr("127.0.0.1").String(), "1")
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	w := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || h.upd.settings.Source != update.ChannelBeta {
		t.Fatalf("busy switch: %d", w.Code)
	}
}

func TestFreshReleaseDoesNotOverwriteSwitchedChannelOrRace(t *testing.T) {
	h := newTestHub(t)
	h.version = "0.7.0"
	h.build = update.Make(h.version, update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.store = &settingsStore{vals: map[string][]byte{}}
	h.upd.settings.Source = update.ChannelBeta
	h.upd.loaded = true
	manifest := update.Manifest{
		Version: "0.9.0-beta.1", Build: 202612011200, Channel: update.ChannelBeta, Edition: h.build.Edition.Marker(),
		Files: map[string]update.File{"linux-amd64": {Name: "personad-linux-amd64.gz"}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.upd.client = &http.Client{Transport: updateLoopTransport(func(r *http.Request) (*http.Response, error) {
		once.Do(func() {
			close(entered)
			<-release
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	handler := h.routes()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.upd.freshRelease(t.Context())
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("freshRelease did not start HTTP check")
	}

	// Switch channel from beta back to stable while freshRelease is in flight.
	w := securityRequest(handler, http.MethodPut, "/api/v1/hub/update/settings", h.cfg.Token, `{"source":"release"}`, "127.0.0.1:1", false)
	if w.Code != http.StatusOK {
		t.Fatalf("channel switch during freshRelease failed: %d %s", w.Code, w.Body)
	}

	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("freshRelease did not finish")
	}

	view := h.upd.view()
	if view.Source != "release" {
		t.Fatalf("source = %q, want release", view.Source)
	}
	if view.Latest != nil {
		t.Fatalf("stale beta freshRelease overwrote switched stable channel: latest=%+v", view.Latest)
	}
	if view.State != "idle" {
		t.Fatalf("state = %q, want idle after stale cross-channel freshRelease", view.State)
	}
}

func TestSyncAndroidConcurrentChannelSwitchNoRace(t *testing.T) {
	h := newTestHub(t)
	h.version = "0.7.0"
	h.build = update.Make(h.version, update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.store = &settingsStore{vals: map[string][]byte{}}
	h.upd.loaded = true
	h.upd.client = &http.Client{Transport: updateLoopTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	handler := h.routes()

	start := make(chan struct{})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for {
			select {
			case <-stop:
				return
			default:
				h.upd.syncAndroid(t.Context())
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer close(stop)
		<-start
		for i := range 40 {
			src := update.ChannelBeta
			if i%2 == 1 {
				src = "release"
			}
			w := securityRequest(handler, http.MethodPut, "/api/v1/hub/update/settings", h.cfg.Token, `{"source":"`+src+`"}`, "127.0.0.1:1", false)
			if w.Code != http.StatusOK {
				t.Errorf("switch %d (%s): %d %s", i, src, w.Code, w.Body)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
}

func TestCheckModeMidCheckRecoveryFailureClearsCheckingState(t *testing.T) {
	h := newTestHub(t)
	h.version = "0.7.0"
	h.build = update.Make(h.version, update.Release, "202611171200", "https://github.com/nwverse/persona/releases/latest/download")
	h.upd.dir = filepath.Join(t.TempDir(), "update")
	manifest := update.Manifest{
		Version: "0.7.0", Build: 202611171200, Channel: update.ChannelStable, Edition: h.build.Edition.Marker(),
		Files: map[string]update.File{"linux-amd64": {Name: "personad-linux-amd64.gz"}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var store installupgrade.InstallState
	var attemptID installupgrade.AttemptID
	h.upd.client = &http.Client{Transport: updateLoopTransport(func(r *http.Request) (*http.Response, error) {
		var p update.Pending
		store, p = prepareControlledAttempt(t, h.upd.dir)
		attemptID, _ = installupgrade.ParseAttemptID(p.ControlledAttempt)
		if err := store.MarkMayCommit(attemptID); err != nil {
			t.Errorf("MarkMayCommit: %v", err)
		}
		if err := store.RecordCommitted(attemptID); err != nil {
			t.Errorf("RecordCommitted: %v", err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	if _, err := h.upd.check(t.Context()); !errors.Is(err, errUpgradeRecovery) {
		t.Fatalf("check err = %v, want errUpgradeRecovery", err)
	}
	if err := store.Resolve(attemptID); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.admitUpdate(); err != nil {
		t.Fatalf("admitUpdate after resolve: %v", err)
	}
	if got := h.upd.view().State; got != "idle" {
		t.Fatalf("state after mid-check recovery resolved = %q, want idle (stuck checking)", got)
	}
}
