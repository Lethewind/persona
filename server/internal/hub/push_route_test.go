//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/relayproto"
)

const refusedRelayURL = "https://relay.example/relay"

// A phone whose relay registration failed says why when it registers, and the hub, which has no apns.json, answers
// that its pushes go nowhere and why (#5998): it used to send empty relay fields and nobody knew.
func TestDeviceRegistrationSaysWhichWay(t *testing.T) {
	h := newTestHub(t)
	mux := h.routes()
	register := func(body string) map[string]any {
		t.Helper()
		code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, body)
		if code != 200 {
			t.Fatalf("register: %d %v", code, out)
		}
		push, _ := out["push"].(map[string]any)
		return push
	}
	got := register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","apns_env":"production","topic":"app.example",
		"relay_error":"403 topic not served"}`)
	if got["route"] != "none" || got["reason"] != "relay_failed" || got["detail"] != "403 topic not served" {
		t.Fatalf("relay refused: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","topic":"app.example"}`)
	if got["route"] != "none" || got["reason"] != "no_token" {
		t.Fatalf("no token: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example"}`)
	if got["route"] != "none" || got["reason"] != "no_relay" {
		t.Fatalf("an app that names no relay: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example",
		"relay_url":"` + refusedRelayURL + `","relay_error":"403 topic not served"}`)
	detail, _ := got["detail"].(string)
	if got["route"] != "none" || got["reason"] != "relay_failed" ||
		!strings.Contains(detail, refusedRelayURL) || !strings.Contains(detail, "403 topic not served") {
		t.Fatalf("relay refused with its URL: %v", got)
	}
	if d, _ := h.push.device("phone"); d.RelayURL != refusedRelayURL {
		t.Fatalf("kept relay URL %q, want %q", d.RelayURL, refusedRelayURL)
	}
	code, out := call(t, mux, "GET", "/api/v1/devices/push", h.cfg.Token, "")
	devices, _ := out["devices"].([]any)
	if code != 200 || len(devices) != 1 {
		t.Fatalf("push routes: %d %v", code, out)
	}
	device, _ := devices[0].(map[string]any)
	if _, ok := device["relay_url"]; ok {
		t.Fatalf("an additive public field beside push: %v", device)
	}
	listed, _ := device["push"].(map[string]any)
	if listed["route"] != "none" || listed["reason"] != "relay_failed" || listed["detail"] != detail {
		t.Fatalf("listed relay refusal: %v", listed)
	}
	// A grant wins over whatever error came with it, and the error is not kept.
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example",
		"push_key":"pk","relay_url":"` + refusedRelayURL + `","relay_grant":"g","relay_error":"stale"}`)
	if got["route"] != "relay" || got["reason"] != nil {
		t.Fatalf("relayed: %v", got)
	}
	if d, _ := h.push.device("phone"); d.RelayError != "" {
		t.Fatalf("kept %q beside a grant", d.RelayError)
	}
	// What a phone says is one bounded line.
	register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","relay_error":"` + strings.Repeat("x\\n", 400) + `"}`)
	if d, _ := h.push.device("phone"); len(d.RelayError) > relayErrorMax+len("…") || strings.Contains(d.RelayError, "\n") {
		t.Fatalf("relay error %d bytes: %q", len(d.RelayError), d.RelayError)
	}
}

// A legacy registration without a topic or a relay still uses the hub's own APNs key.
func TestDirectHubRoutesDirect(t *testing.T) {
	h := newTestHub(t)
	h.push.direct = &apns.Client{}
	h.push.register(Device{DeviceID: "mac"})
	if r, _ := h.push.routeOfID("mac"); r.Route != "none" || r.Reason != "no_token" || h.pushReady() {
		t.Fatalf("no token %+v ready=%v", r, h.pushReady())
	}
	h.push.register(Device{DeviceID: "phone", APNSToken: "aa", RelayError: "403 topic not served"})
	if r, _ := h.push.routeOfID("phone"); r.Route != "direct" || r.Reason != "" || !h.pushReady() {
		t.Fatalf("route %+v ready=%v", r, h.pushReady())
	}
}

func TestPushRoutesByTopic(t *testing.T) {
	direct := &apns.Client{Cfg: apns.Config{Topic: "custom.example"}}
	for _, tc := range []struct {
		name          string
		key           *apns.Client
		private, host bool
		topic, want   string
	}{
		{name: "direct only", key: direct, topic: "custom.example", want: pushDirect},
		{name: "relay only", host: true, topic: "official.example", want: pushRelay},
		{name: "direct preferred", key: direct, host: true, topic: "custom.example", want: pushDirect},
		{name: "mixed topics", key: direct, host: true, topic: "official.example", want: pushRelay},
		{name: "legacy direct", key: direct, want: pushDirect},
		{name: "topicless relay", key: direct, host: true, want: pushRelay},
		{name: "unmatched direct key", key: direct, topic: "official.example", want: pushNone},
		{name: "private rejects relay", key: direct, private: true, host: true, topic: "official.example", want: pushNone},
		{name: "private direct", key: direct, private: true, host: true, topic: "custom.example", want: pushDirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Pusher{direct: tc.key, privateOnly: tc.private}
			d := Device{APNSToken: "aa", Topic: tc.topic}
			if tc.host {
				d.RelayURL, d.RelayGrant, d.PushKey = refusedRelayURL, "grant", "key"
			}
			requireEqual(t, p.routeOf(d).Route, tc.want, "device push route")
			requireEqual(t, p.reachable(d), tc.want != pushNone, "push reachability")
		})
	}
}

// The way is there but the relay would not take the last push: said, with its words, until a push goes again; a new
// registration (a new token) starts clean.
func TestRelayFailureIsShownUntilAPushGoes(t *testing.T) {
	h, f, _ := relayHub(t)
	h.push.retryWaits = nil
	f.resp = apns.Result{Status: 403, Reason: "InvalidProviderToken"}
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	f.wait(t, 1)
	r := waitRoute(t, h.push, func(r pushRoute) bool { return r.Reason == pushFailed })
	if r.Route != "relay" || !strings.Contains(r.Detail, "InvalidProviderToken") || r.FailedAt == nil {
		t.Fatalf("after a refused push: %+v", r)
	}
	f.mu.Lock()
	f.resp = apns.Result{}
	f.mu.Unlock()
	h.push.notifyDone("m1", "笔记本", "s1", "t", "y", nil)
	f.wait(t, 2)
	waitRoute(t, h.push, func(r pushRoute) bool { return r.Route == "relay" && r.Reason == "" })

	d, _ := h.push.device("phone")
	h.push.pushed(d, errString("503 relay down"))
	if r, _ := h.push.routeOfID("phone"); r.Reason != pushFailed {
		t.Fatalf("expected recorded failure before re-register: %+v", r)
	}
	d.APNSToken = "b2c3d4e5f60718a9b2c3d4e5f60718a9"
	h.push.register(d)
	if r, _ := h.push.routeOfID("phone"); r.Reason != "" {
		t.Fatalf("a new token kept the old failure: %+v", r)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func waitRoute(t *testing.T, p *Pusher, ok func(pushRoute) bool) pushRoute {
	t.Helper()
	var r pushRoute
	for range 300 {
		r, _ = p.routeOfID("phone")
		if ok(r) {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("route stayed %+v", r)
	return r
}

// Settings › Devices: each credential's row shows the way of the device it registered last.
func TestRoutesByCredential(t *testing.T) {
	h := newTestHub(t)
	h.push.register(Device{DeviceID: "old", APNSToken: "aa", Credential: "dev_phone"})
	time.Sleep(2 * time.Millisecond)
	h.push.register(Device{DeviceID: "new", APNSToken: "bb", Credential: "dev_phone", RelayError: "301 https://relay.example/"})
	h.push.register(Device{DeviceID: "paired", APNSToken: "cc"}) // the pairing token: no row in Settings › Devices
	got := h.push.routesByCredential()
	if len(got) != 1 || got["dev_phone"].Reason != pushRelayFailed || got["dev_phone"].Detail != "301 https://relay.example/" {
		t.Fatalf("routes %+v", got)
	}
	code, out := call(t, h.routes(), "GET", "/api/v1/auth/tokens", h.cfg.Token, "")
	if push, _ := out["push"].(map[string]any); code != 200 || push["dev_phone"] == nil {
		t.Fatalf("tokens list: %d %v", code, out)
	}
}

// An Android phone or a browser that only saved notification settings never registers for APNs (it is notified over
// the WebSocket): Settings › Devices shows no push line for its token (#1911), as `hub doctor` leaves it out. An iPhone
// that registered without a token still says why.
func TestRoutesByCredentialSkipsSettingsOnlyRows(t *testing.T) {
	h := newTestHub(t)
	if err := h.push.setPrefsBy("android-1", "cred-android", defaultPrefs()); err != nil {
		t.Fatal(err)
	}
	if err := h.push.setPrefsBy("web-1", "cred-web", defaultPrefs()); err != nil {
		t.Fatal(err)
	}
	h.push.register(Device{DeviceID: "ios-1", Kind: "ios", Credential: "cred-ios", CredentialID: "cred-ios"})
	// A settings row saved after a registration under the same token does not hide the registered device, even when
	// it is the newer row (the database stamps it now(), db.SetDevicePrefs).
	h.push.register(Device{DeviceID: "ipad-1", Kind: "ipad", APNSToken: "aa", Credential: "cred-ipad", RelayError: "403 topic not served"})
	if err := h.push.setPrefsBy("ipad-browser", "cred-ipad", defaultPrefs()); err != nil {
		t.Fatal(err)
	}
	h.push.mu.Lock()
	row := h.push.devices["ipad-browser"]
	row.UpdatedAt = time.Now().Add(time.Hour)
	h.push.devices["ipad-browser"] = row
	h.push.mu.Unlock()

	got := h.push.routesByCredential()
	for _, cred := range []string{"cred-android", "cred-web"} {
		if r, ok := got[cred]; ok {
			t.Fatalf("%s: a settings-only row has a push way %+v", cred, r)
		}
	}
	if r := got["cred-ios"]; r.Route != pushNone || r.Reason != pushNoToken {
		t.Fatalf("iPhone without a token: %+v", r)
	}
	if r := got["cred-ipad"]; r.Reason != pushRelayFailed {
		t.Fatalf("registered iPad: %+v", r)
	}

	code, out := call(t, h.routes(), "GET", "/api/v1/auth/tokens", h.cfg.Token, "")
	push, _ := out["push"].(map[string]any)
	if code != 200 || len(push) != 2 || push["cred-android"] != nil || push["cred-web"] != nil || push["cred-ios"] == nil {
		t.Fatalf("tokens list: %d %v", code, out)
	}
}

// `hub doctor` lists every device and its way; a watch cannot read the list.
func TestDoctorListsPushRoutes(t *testing.T) {
	h := newTestHub(t)
	h.push.register(Device{DeviceID: "a", Name: "我的 iPhone", Kind: "iphone", APNSToken: "aa", RelayError: "403 topic not served"})
	h.push.register(Device{DeviceID: "prefs-only"}) // a browser's settings row: not a push device
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	get := func(ctx context.Context, path string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		return http.DefaultClient.Do(req)
	}
	d := &doctorReport{l: i18n.ZhHans} // the wording the report had before it spoke other languages
	d.pushRoutes(context.Background(), get)
	text := reportText(d)
	for _, want := range []string{"有问题｜推送", "没有 apns.json", "1 台设备", "我的 iPhone（iphone）：收不到后台推送：向推送中继登记失败（403 topic not served）"} {
		if !strings.Contains(text, want) {
			t.Fatalf("doctor missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "prefs-only") {
		t.Fatalf("doctor listed a settings-only row:\n%s", text)
	}
	en := &doctorReport{l: i18n.En}
	en.pushRoutes(context.Background(), get)
	if text := reportText(en); !strings.Contains(text, "Problem | Push: The Persona server has no apns.json") || !strings.Contains(text, "; 1 device can’t get pushes") ||
		!strings.Contains(text, "  我的 iPhone (iphone): Can’t get background pushes: registering with the push relay failed (403 topic not served)") {
		t.Fatalf("en:\n%s", text)
	}
	if allowed(principal{Role: roleAnswer}, http.MethodGet, "/api/v1/devices/push") {
		t.Fatal("a watch may read every device's push way")
	}
	var body struct {
		Devices []pushDevice `json:"devices"`
	}
	resp, err := get(context.Background(), "/api/v1/devices/push")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if len(body.Devices) != 1 || body.Devices[0].Push.Reason != pushRelayFailed {
		t.Fatalf("devices %+v", body.Devices)
	}

	h.push.register(Device{DeviceID: "b", Name: "Work iPhone", Kind: "iphone", APNSToken: "bb",
		RelayURL: refusedRelayURL, RelayError: "403 app.example not served"})
	// A redirect and a network failure still name the relay in their route detail, but get no refusal advice.
	h.push.register(Device{DeviceID: "moved", Name: "Moved iPhone", Kind: "iphone", APNSToken: "cc",
		RelayURL: refusedRelayURL, RelayError: "301 https://relay.example/new"})
	h.push.register(Device{DeviceID: "offline", Name: "Offline iPhone", Kind: "iphone", APNSToken: "dd",
		RelayURL: refusedRelayURL, RelayError: "dial tcp: timeout"})
	for _, tc := range []struct {
		lang              i18n.Lang
		failure, guidance string
	}{
		{i18n.En, "Work iPhone (iphone): Can’t get background pushes: registering with the push relay failed",
			"Check the relay's health and the topics it serves"},
		{i18n.ZhHans, "Work iPhone（iphone）：收不到后台推送：向推送中继登记失败",
			"请检查该中继的健康状况及其提供服务的 topic"},
		{i18n.Ja, "Work iPhone（iphone）：バックグラウンドのプッシュ通知を受け取れません：プッシュリレーへの登録に失敗しました",
			"リレーの稼働状況と対応しているトピックを確認してください"},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			d := &doctorReport{l: tc.lang}
			d.pushRoutes(context.Background(), get)
			text := reportText(d)
			for _, want := range []string{tc.failure, refusedRelayURL, "403 app.example not served", tc.guidance} {
				if !strings.Contains(text, want) {
					t.Errorf("doctor missing %q:\n%s", want, text)
				}
			}
			if got := strings.Count(text, tc.guidance); got != 1 {
				t.Errorf("refusal advice appeared %d times, want once (not for a redirect or network error):\n%s", got, text)
			}
		})
	}
	for _, tc := range []struct {
		route pushRoute
		want  string
	}{
		{pushRoute{Route: pushNone, Reason: pushNoRelay}, "Can’t get background pushes: the Persona server has no apns.json and the device reported no relay (the build has no relay configured, or the app is too old)"},
		{pushRoute{Route: pushDirect}, "Straight to APNs"},
		{pushRoute{Route: pushRelay}, "Through the push relay"},
	} {
		if got := pushRouteLine(i18n.En, tc.route); got != tc.want {
			t.Errorf("existing route wording %q, want %q", got, tc.want)
		}
	}
}

// The hub-wide direct flag no longer decides the doctor summary once #28466 routes per device: with an apns.json
// topic, a device on another topic goes through its relay. The summary must follow the devices' routes (#28602).
func TestDoctorPushSummaryFollowsDeviceRoutes(t *testing.T) {
	body := func(direct bool, routes ...string) string {
		devs := ""
		for _, r := range routes {
			if devs != "" {
				devs += ","
			}
			devs += `{"device_id":"` + r + `","name":"` + r + `","push":{"route":"` + r + `"}}`
		}
		return `{"direct":` + strconv.FormatBool(direct) + `,"devices":[` + devs + `],"web":[]}`
	}
	get := func(payload string) func(context.Context, string) (*http.Response, error) {
		return func(ctx context.Context, _ string) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(payload)),
			}, nil
		}
	}
	cases := []struct {
		name    string
		lang    i18n.Lang
		direct  bool
		routes  []string
		want    string
		notWant string
	}{
		{name: "mixed en", lang: i18n.En, direct: true, routes: []string{pushDirect, pushRelay}, want: "Some devices go straight to APNs and others"},
		{name: "all relay despite key en", lang: i18n.En, direct: true, routes: []string{pushRelay, pushRelay}, want: "every device goes through the relay", notWant: "pushes straight to APNs"},
		{name: "all direct en", lang: i18n.En, direct: true, routes: []string{pushDirect}, want: "pushes straight to APNs"},
		{name: "no routable falls back to hub flag en", lang: i18n.En, direct: false, routes: []string{pushNone}, want: "has no apns.json"},
		{name: "mixed zh", lang: i18n.ZhHans, direct: true, routes: []string{pushDirect, pushRelay}, want: "部分设备直连 APNs，其余"},
		{name: "mixed ja", lang: i18n.Ja, direct: true, routes: []string{pushDirect, pushRelay}, want: "一部の端末は APNs に直接"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &doctorReport{l: tc.lang}
			d.pushRoutes(context.Background(), get(body(tc.direct, tc.routes...)))
			text := reportText(d)
			if !strings.Contains(text, tc.want) {
				t.Fatalf("summary missing %q:\n%s", tc.want, text)
			}
			if tc.notWant != "" && strings.Contains(text, tc.notWant) {
				t.Fatalf("summary still says %q:\n%s", tc.notWant, text)
			}
		})
	}
}

// An older hub has no such list: the doctor says to upgrade instead of reporting nothing.
func TestDoctorPushOnAnOlderHub(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	d := &doctorReport{l: i18n.ZhHans}
	d.pushRoutes(context.Background(), func(ctx context.Context, path string) (*http.Response, error) {
		return http.Get(srv.URL + path)
	})
	if out := reportText(d); !strings.Contains(out, "版本太旧") {
		t.Fatalf("doctor: %s", out)
	}
}

func TestPushedIgnoresStaleAndRemovedDeviceFailures(t *testing.T) {
	t.Run("stale failure after target change does not poison new registration", func(t *testing.T) {
		p := newPusher(t.TempDir(), nil, t.Logf)
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayURL:   refusedRelayURL,
			RelayGrant: "grant-1",
		}
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			name   string
			mutate func(*Device)
		}{
			{"token", func(d *Device) { d.APNSToken = "tok-2" }},
			{"relay_url", func(d *Device) { d.RelayURL = "https://relay-2.example/relay" }},
			{"push_key", func(d *Device) { d.PushKey = "key-2" }},
			{"topic", func(d *Device) { d.Topic = "app.example.v2" }},
			{"apns_env", func(d *Device) { d.APNSEnv = "sandbox" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if err := p.register(orig); err != nil {
					t.Fatal(err)
				}
				p.pushed(orig, errString("stale failure"))
				if r, _ := p.routeOfID(orig.DeviceID); r.Reason != pushFailed {
					t.Fatalf("expected failure on original target: %+v", r)
				}
				updated := orig
				tc.mutate(&updated)
				if err := p.register(updated); err != nil {
					t.Fatal(err)
				}
				if r, _ := p.routeOfID(orig.DeviceID); r.Reason != "" {
					t.Fatalf("changing %s kept prior failure: %+v", tc.name, r)
				}
				// A late in-flight failure for orig must not poison updated.
				p.pushed(orig, errString("late error for old target"))
				if r, _ := p.routeOfID(orig.DeviceID); r.Reason != "" {
					t.Fatalf("late failure after %s change poisoned route: %+v", tc.name, r)
				}
				p.mu.Lock()
				_, leaked := p.failed[orig.DeviceID]
				p.mu.Unlock()
				if leaked {
					t.Fatalf("late failure after %s change recorded p.failed entry", tc.name)
				}
			})
		}
	})

	t.Run("late failure after sign-out does not leak p.failed entry", func(t *testing.T) {
		p := newPusher(t.TempDir(), nil, t.Logf)
		d := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			Credential: "cred-a",
			RelayURL:   refusedRelayURL,
			RelayGrant: "grant-1",
			PushKey:    "key-1",
		}
		if err := p.register(d); err != nil {
			t.Fatal(err)
		}
		p.signedOut("cred-a")
		p.pushed(d, errString("late 503 after signout"))
		if left := bookkeepingOf(p, d.DeviceID); len(left) > 0 {
			t.Fatalf("late failure after sign-out left bookkeeping %v", left)
		}
	})

	t.Run("relay retry abort on registration change does not mark new route failed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"temporary outage"}`))
		}))
		defer srv.Close()

		p := newPusher(t.TempDir(), nil, t.Logf)
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayURL:   srv.URL,
			RelayGrant: "grant-1",
		}
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		updated := orig
		updated.APNSToken = "tok-2"
		p.sleep = func(time.Duration) {
			if err := p.register(updated); err != nil {
				t.Errorf("re-register during retry sleep: %v", err)
			}
		}
		_, err := p.postRelayWithRetry(orig, relayproto.PushRequest{Type: "alert", Priority: "10"}, []time.Duration{time.Millisecond}, 0)
		if !errors.Is(err, errRegistrationChanged) {
			t.Fatalf("got err=%v, want errRegistrationChanged", err)
		}
		if r, _ := p.routeOfID(orig.DeviceID); r.Route != pushRelay || r.Reason != "" {
			t.Fatalf("relay retry abort poisoned new route: %+v", r)
		}
		p.mu.Lock()
		_, hasFailed := p.failed[orig.DeviceID]
		p.mu.Unlock()
		if hasFailed {
			t.Fatal("relay retry abort left p.failed entry for re-registered device")
		}
	})

	t.Run("grant renewal rejects topic change without poisoning new route", func(t *testing.T) {
		var p *Pusher
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayGrant: "grant-old",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/push":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired grant"}`))
			case "/v1/register":
				updated := orig
				updated.Topic = "app.example.v2"
				updated.RelayGrant = "grant-v2"
				if err := p.register(updated); err != nil {
					t.Errorf("re-register during grant renewal: %v", err)
				}
				_, _ = w.Write([]byte(`{"grant":"grant-renewed-for-old-topic"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p = newPusher(t.TempDir(), nil, t.Logf)
		orig.RelayURL = srv.URL
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		_, err := p.postRelayWithRetry(orig, relayproto.PushRequest{Type: "alert", Priority: "10"}, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "push registration changed during grant renewal") {
			t.Fatalf("got err=%v, want grant renewal registration-changed error", err)
		}
		cur, ok := p.device(orig.DeviceID)
		if !ok || cur.Topic != "app.example.v2" || cur.RelayGrant != "grant-v2" {
			t.Fatalf("grant renewal clobbered updated registration: %+v", cur)
		}
		if r, _ := p.routeOfID(orig.DeviceID); r.Route != pushRelay || r.Reason != "" {
			t.Fatalf("stale grant renewal error poisoned new route: %+v", r)
		}
	})
}
