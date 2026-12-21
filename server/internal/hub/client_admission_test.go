package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func admissionHeaders() http.Header {
	headers := make(http.Header)
	headers.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
	headers.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
	headers.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
	return headers
}

func admissionRequest(handler http.Handler, method, path, token string, headers http.Header) *httptest.ResponseRecorder {
	var body io.Reader
	if method == http.MethodPut && path == "/api/v1/read-settings" {
		body = strings.NewReader(`{"manual":true}`)
	}
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = "127.0.0.1:1234"
	if headers != nil {
		req.Header = headers.Clone()
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func TestClientAdmissionBuildFloor(t *testing.T) {
	hub := newTestHub(t)
	const socket = "/api/v1/ws?platform=web&client_protocol=1&min_hub_protocol=1"
	for _, test := range []struct {
		name, path, header, build string
		minClientProtocol         int
		want                      string
	}{
		{"web HTTP", "/api/v1/read-settings", "Web/1", "", 0, ""},
		{"web socket", socket, "", "", 0, ""},
		{"cli skips build floor", "/api/v1/read-settings", "cli/dev", "", 0, ""},
		{"old native app", "/api/v1/read-settings", "ios/1", "9", 0, "app_too_old"},
		{"native header wins", socket, "android/1", "9", 0, "app_too_old"},
		{"no HTTP query exemption", "/api/v1/read-settings?platform=web", "", "", 0, "app_too_old"},
		{"old tab", socket, "", "", 2, "app_too_old"},
		{"old hub", "/api/v1/ws?platform=web&client_protocol=1&min_hub_protocol=" + strconv.Itoa(proto.Protocol+1), "", "", 0, "hub_too_old"},
		{"missing protocol", "/api/v1/ws?platform=web&client_protocol=1", "", "", 0, "app_too_old"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			if req.URL.Path != "/api/v1/ws" {
				req.Header.Set("X-Persona-Client-Protocol", "1")
				req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
			}
			if test.header != "" {
				req.Header.Set("X-Persona-Client", test.header)
			}
			req.Header.Set("X-Persona-App-Build", test.build)
			logRequests(hub, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				client := declaredClient(r)
				code, err := client.incompatibility(10, test.minClientProtocol)
				if code != test.want || (err == nil) != (test.want == "") {
					t.Fatalf("%+v: got %q, %v; want %q", client, code, err, test.want)
				}
			})).ServeHTTP(httptest.NewRecorder(), req)
		})
	}
}

func TestClientAdmissionHTTP(t *testing.T) {
	hub := newTestHub(t)
	handler := hub.routes()
	const path = "/api/v1/read-settings"
	newer := admissionHeaders()
	newer.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol+1))
	if got := admissionRequest(handler, "GET", path, "", newer); got.Code != http.StatusUnauthorized {
		t.Fatalf("admission preceded authentication: %d", got.Code)
	}
	check := func(headers http.Header, code string) {
		t.Helper()
		got := admissionRequest(handler, "GET", path+"?client_protocol=99&min_hub_protocol=1&app_build=999", hub.cfg.Token, headers)
		if code == "" {
			if got.Code != http.StatusOK {
				t.Fatalf("compatible GET: %d %s", got.Code, got.Body)
			}
			return
		}
		body := errorResponse(t, got)
		if got.Code != http.StatusConflict || body["code"] != code || body["error"] == "" ||
			body["min_client_protocol"] != float64(proto.MinClientProtocol) || body["hub_protocol"] != float64(proto.Protocol) {
			t.Fatalf("GET: %d %v, want %s", got.Code, body, code)
		}
	}
	check(admissionHeaders(), "")
	check(newer, "hub_too_old")
	if proto.MinClientProtocol == 0 && proto.MinAppBuild == 0 {
		check(nil, "")
		return
	}
	check(nil, "app_too_old")
	if proto.MinClientProtocol > 1 {
		headers := admissionHeaders()
		headers.Set("X-Persona-Client-Protocol", strconv.Itoa(proto.MinClientProtocol-1))
		check(headers, "app_too_old")
	}
	for _, key := range []string{"X-Persona-Client-Protocol", "X-Persona-Min-Hub-Protocol"} {
		headers := admissionHeaders()
		headers.Del(key)
		check(headers, "app_too_old")
		headers.Set(key, "9999999999999999999999999999999")
		check(headers, "app_too_old")
	}
	if proto.MinAppBuild > 0 {
		headers := admissionHeaders()
		headers.Set("X-Persona-App-Build", strconv.Itoa(proto.MinAppBuild-1))
		check(headers, "app_too_old")
	}
}

// A2A speaks its own A2A-Version negotiation, so at floor 2 its two standard
// endpoints need no Persona protocol headers; other scoped routes still 409 (#35436).
func TestClientAdmissionStandardA2ANeedsNoPersonaHeaders(t *testing.T) {
	h := newTestHub(t)
	h.routes()
	who := principal{Role: roleScoped}
	for _, c := range []struct {
		m, p  string
		block bool
	}{
		{http.MethodGet, "/api/v1/a2a/mid/sid/.well-known/agent-card.json", false},
		{http.MethodPost, "/api/v1/a2a/mid/sid/rpc", false},
		{http.MethodGet, "/api/v1/sessions", true},
	} {
		rec := httptest.NewRecorder()
		got := h.admitClient(rec, httptest.NewRequest(c.m, c.p, nil), who)
		if c.block && (got != nil || rec.Code != http.StatusConflict || errorResponse(t, rec)["code"] != "app_too_old") || !c.block && got == nil {
			t.Fatalf("%s: admitted=%v code=%d %s", c.p, got != nil, rec.Code, rec.Body)
		}
	}
}

func TestClientAdmissionNoDatabaseSideEffects(t *testing.T) {
	hub := newTestHub(t)
	store := testDB(t)
	hub.store = store
	ctx := t.Context()
	token := randomHex(24)
	device := db.DeviceToken{ID: randomHex(12), Name: "Test", Kind: "phone", Role: roleFull}
	if err := store.CreateDeviceToken(ctx, device, hashToken(token)); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, readSettingsKey, readSettings{}); err != nil {
		t.Fatal(err)
	}
	handler := hub.routes()
	snapshot := func() (readSettings, int64, *db.DeviceToken) {
		t.Helper()
		var current readSettings
		revision, ok, err := store.SettingWithRevision(ctx, readSettingsKey, &current)
		if err != nil || !ok {
			t.Fatalf("read settings: %v %v", ok, err)
		}
		row, err := store.DeviceTokenByHash(ctx, hashToken(token))
		if err != nil || row == nil {
			t.Fatalf("read device: %v", err)
		}
		return current, revision, row
	}
	before, revision, credential := snapshot()
	headers := admissionHeaders()
	headers.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol+1))
	checkDenied := func(headers http.Header, code string) {
		t.Helper()
		for _, method := range []string{"GET", "PUT"} {
			got := admissionRequest(handler, method, "/api/v1/read-settings", token, headers)
			if got.Code != http.StatusConflict || errorResponse(t, got)["code"] != code {
				t.Fatalf("%s: %d %s", method, got.Code, got.Body)
			}
		}
	}
	checkDenied(headers, "hub_too_old")
	if proto.MinClientProtocol > 0 || proto.MinAppBuild > 0 {
		checkDenied(nil, "app_too_old")
		old := admissionHeaders()
		old.Set("X-Persona-Client-Protocol", "1")
		old.Set("X-Persona-App-Build", "0")
		if proto.MinClientProtocol > 1 || proto.MinAppBuild > 0 {
			checkDenied(old, "app_too_old")
		}
	}
	waitNoWriteInFlight(t, hub)
	after, nextRevision, nextCredential := snapshot()
	if before != after || revision != nextRevision || !reflect.DeepEqual(credential, nextCredential) || hub.events != nil {
		t.Fatal("rejected traffic changed a setting, device row or event stream")
	}
	got := admissionRequest(handler, "PUT", "/api/v1/read-settings", token, admissionHeaders())
	waitNoWriteInFlight(t, hub)
	updated, _, _ := snapshot()
	if got.Code != http.StatusOK || !updated.Manual || hub.events == nil {
		t.Fatalf("admitted write did not persist and broadcast: %d %s", got.Code, got.Body)
	}
}

func TestClientAdmissionBeforeReplay(t *testing.T) {
	hub := newTestHub(t)
	hub.broadcast(map[string]any{"type": "todos"})
	server := httptest.NewServer(hub.routes())
	defer server.Close()
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/ws?event_seq=0&event_stream=" + hub.events.stream
	check := func(query string, headers http.Header, code string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if headers == nil {
			headers = make(http.Header)
		}
		headers.Set("Authorization", "Bearer "+hub.cfg.Token)
		conn, _, err := websocket.Dial(ctx, endpoint+query, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		var hello, next map[string]any
		if err := wsjson.Read(ctx, conn, &hello); err != nil || hello["type"] != "hello" || hello["protocol"] != float64(proto.Protocol) ||
			hello["min_client_protocol"] != float64(proto.MinClientProtocol) || hello["min_app_build"] != float64(proto.MinAppBuild) {
			t.Fatalf("hello: %v, %v", hello, err)
		}
		if err := wsjson.Read(ctx, conn, &next); err != nil {
			t.Fatal(err)
		}
		if code == "" {
			if hello["resumed"] != true || next["type"] != "todos" {
				t.Fatalf("admitted client missed replay: %v %v", hello, next)
			}
			return
		}
		hub.mu.Lock()
		registered := len(hub.clients) + len(hub.wsConnections) + len(hub.bus.audience.subs) + len(hub.bus.audience.ui)
		hub.mu.Unlock()
		if registered != 0 || len(hello) != 6 || hello["server_version"] != hub.version || hello["build"] == nil ||
			next["type"] != "error" || next["code"] != code || next["error"] == nil {
			t.Fatalf("rejected handshake: registered=%d hello=%v next=%v", registered, hello, next)
		}
		if _, data, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("wanted close without replay, got %s %v", data, err)
		}
	}
	query := fmt.Sprintf("&client_protocol=%d&app_build=%d", max(1, proto.MinClientProtocol), max(1, proto.MinAppBuild))
	check(query+"&min_hub_protocol="+strconv.Itoa(proto.Protocol+1), nil, "hub_too_old")
	newer := admissionHeaders()
	newer.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol+1))
	check(query+"&min_hub_protocol=1", newer, "hub_too_old")
	if proto.MinClientProtocol > 0 || proto.MinAppBuild > 0 {
		check("", nil, "app_too_old")
		check(query, nil, "app_too_old")
		if proto.MinClientProtocol > 1 {
			check("&client_protocol=1&min_hub_protocol=1&app_build=999", nil, "app_too_old")
		}
	} else {
		check("", nil, "")
	}
	check(query+"&min_hub_protocol=1", nil, "")
	check("", admissionHeaders(), "")
}

func TestClientAdmissionRecoveryWiring(t *testing.T) {
	h := newTestHub(t)
	h.routes()
	oldHub := admissionHeaders()
	oldHub.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol+1)) // hub_too_old
	admit := func(method, path string, who principal, hdr http.Header) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.Header = hdr.Clone()
		return h.admitClient(httptest.NewRecorder(), r, who)
	}
	if admit("POST", "/api/v1/hub/update/check", principal{}, oldHub) == nil {
		t.Fatal("hub_too_old update check blocked")
	}
	if admit("POST", "/api/v1/hub/update/check", principal{}, nil) != nil {
		t.Fatal("app_too_old must not steer a hub update")
	}
	who := principal{ID: "dev1", Role: roleFull}
	r := admit("GET", "/api/v1/auth/tokens", who, oldHub)
	if r == nil || !compat.RecoverySelfList(r.Context()) {
		t.Fatal("self list not marked")
	}
	rec := httptest.NewRecorder()
	h.apiMux.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"current":"dev1"}`+"\n" {
		t.Fatalf("self list scope: %d %q", rec.Code, rec.Body.String())
	}
	for id, allowed := range map[string]bool{"dev1": true, "dev2": false} {
		if got := admit("DELETE", "/api/v1/auth/tokens/"+id, who, oldHub); (got != nil) != allowed {
			t.Fatalf("delete %s admitted=%v want %v", id, got != nil, allowed)
		}
	}
}

func TestClientAdmissionBrowserSignIn(t *testing.T) {
	fixture := newBrowserFixture(t)
	fixture.h.recovery = &fakeRecoveryService{}
	session := fixture.signIn(t, nil)
	if status, _ := call(t, fixture.mux, "GET", "/api/v1/hub/recovery", session["token"].(string), ""); status != http.StatusOK {
		t.Fatalf("browser could not reach recovery: %d", status)
	}
	_, watch := call(t, fixture.mux, "POST", "/api/v1/auth/tokens", fixture.h.cfg.Token, `{"name":"Watch","kind":"watch"}`)
	if status, _ := call(t, fixture.mux, "POST", "/api/v1/hub/update/backups/fixture/apply", watch["token"].(string), ""); status != http.StatusForbidden {
		t.Fatalf("restore bypassed device permissions: %d", status)
	}
}

func TestClientAdmissionRecovery(t *testing.T) {
	hub := newTestHub(t)
	hub.recovery = &fakeRecoveryService{}
	web := filepath.Join(hub.cfg.dir, "web")
	if err := os.MkdirAll(filepath.Join(web, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"index.html", "assets/main.js"} {
		if err := os.WriteFile(filepath.Join(web, file), []byte("recovery shell"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handler := hub.routes()
	headers := admissionHeaders()
	headers.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol+1))
	if proto.MinClientProtocol > 0 || proto.MinAppBuild > 0 {
		headers = nil
	}
	for _, path := range []string{"/", "/?safe_ui=1", "/settings/hub/recovery", "/assets/main.js"} {
		got := admissionRequest(handler, "GET", path, "", headers)
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "recovery shell") {
			t.Errorf("%s: %d %s", path, got.Code, got.Body)
		}
	}
	for _, route := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/v1/health", 200},
		{"GET", "/api/v1/hub/recovery", 200},
		{"POST", "/api/v1/hub/recovery/bundles/fixture/inspect", 200},
		{"POST", "/api/v1/hub/recovery/bundles/fixture/verify", 200},
		{"GET", "/api/v1/hub/update", 200},
		{"POST", "/api/v1/hub/update/backups/fixture/apply", 409},
	} {
		got := admissionRequest(handler, route.method, route.path, hub.cfg.Token, headers)
		if got.Code != route.status || strings.Contains(got.Body.String(), "too_old") {
			t.Errorf("%s: %d %s", route.path, got.Code, got.Body)
		}
	}
	hub.upd.loaded, hub.upd.settings.Source = true, "web-dev"
	hub.upd.target = func() (string, error) { return filepath.Join(hub.cfg.dir, "personad"), nil }
	hub.upd.devRun = func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, _ map[string]any, _ any, _ func(), _ func(update.DevelopmentProgress)) error {
		if operation != "backup_scope" {
			t.Fatalf("unexpected operation: %s", operation)
		}
		return nil
	}
	if got := admissionRequest(handler, "GET", "/api/v1/hub/update/backup-scope?path=data", hub.cfg.Token, headers); got.Code != http.StatusOK {
		t.Errorf("backup scope: %d %s", got.Code, got.Body)
	}
	for _, route := range []string{"POST hub/update", "POST hub/update/cancel", "POST hub/update/backup-scope", "POST hub/update/check", "PUT hub/update/settings", "POST hub/update/backups/fixture/apply/extra", "GET auth/tokens"} {
		method, path, _ := strings.Cut(route, " ")
		got := admissionRequest(handler, method, "/api/v1/"+path, hub.cfg.Token, headers)
		if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "too_old") {
			t.Errorf("%s not blocked: %d %s", route, got.Code, got.Body)
		}
	}
	if got := admissionRequest(handler, "POST", "/api/v1/hub/update/backups/fixture/apply", "", headers); got.Code != http.StatusUnauthorized {
		t.Fatalf("restore lost authentication: %d", got.Code)
	}
}

func TestClientAdmissionSwitchDrainsWithoutDatabaseCutover(t *testing.T) {
	floor := max(2, proto.MinClientProtocol+1)
	publisher := newPublisherWith(t, "v2.0.0", 202611021700, func(manifest *update.Manifest) {
		manifest.MinClientProtocol = floor
		manifest.MinAppBuild = proto.MinAppBuild
	})
	hub, _, target, _ := updatingHub(t, publisher, update.Release)
	handler := hub.routes()
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	headers := admissionHeaders()
	headers.Set("X-Persona-Client-Protocol", strconv.Itoa(floor))
	headers.Set("Authorization", "Bearer "+hub.cfg.Token)
	conn, _, err := websocket.Dial(ctx, server.URL+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	handover := make(chan struct{})
	hub.upd.handover = func(context.Context, string, int64) error {
		close(handover)
		return errors.New("standby failed")
	}
	if _, err := hub.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	writer := hub.quiesceGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}))
	go func() {
		defer close(finished)
		admissionRequest(writer, "PUT", "/api/v1/read-settings", hub.cfg.Token, headers)
	}()
	<-entered
	if err := hub.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(t, hub.upd, "old slot to stop admitting work", func() bool {
		hub.quiesce.mu.Lock()
		defer hub.quiesce.mu.Unlock()
		return hub.quiesce.paused
	})
	for _, route := range []string{"GET /api/v1/read-settings", "PUT /api/v1/read-settings", "GET /api/v1/ws"} {
		method, path, _ := strings.Cut(route, " ")
		if got := admissionRequest(handler, method, path, hub.cfg.Token, headers); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("old slot accepted %s while draining: %d", route, got.Code)
		}
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") {
		t.Fatalf("changed executable before drain: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping","id":"late"}`)); err != nil {
		t.Fatal(err)
	}
	for {
		var frame struct{ Type string }
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusGoingAway {
				t.Fatal(err)
			}
			break
		}
		if frame.Type == "pong" {
			t.Fatal("old socket continued processing commands")
		}
	}
	close(release)
	<-finished
	select {
	case <-handover:
	case <-ctx.Done():
		t.Fatal("handover did not follow the drain")
	}
	waitForUpdate(t, hub.upd, "failed standby rollback", func() bool { return hub.upd.view().State == "failed" })
	if got := admissionRequest(handler, "GET", "/api/v1/read-settings", hub.cfg.Token, headers); got.Code != http.StatusOK {
		t.Fatalf("admission did not recover after rollback: %d", got.Code)
	}
}
