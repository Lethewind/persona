package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// Universal helpers for every hub compile shard. This file carries no shard tag and no
// Test/Benchmark/Fuzz/Example function, so every shard binary links the same shared fixtures.
// Declarations moved here must not carry per-file time.Sleep baseline entries.
// The push payload and preference shortcuts build the same payloads and rows as the hub methods they mirror.

// disablePushGradingForTest explicitly turns push grading off for unit tests that exercise
// non-graded push delivery (e.g. NotifyDone, P1 health reminders, or default-level POST /api/v1/notify)
// on hubs with or without a backing store.
func disablePushGradingForTest(t *testing.T, p *Pusher) {
	t.Helper()
	if p == nil {
		return
	}
	if p.store != nil {
		if err := p.setPushGrading(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		return
	}
	sw, cache := p.gradingRuntimes()
	sw.Override(false, true)
	cache.invalidate()
}

func gradingNotification(level, key, title string) assistantwire.Notification {
	return assistantwire.Notification{
		ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
		Title: title, Body: "body of " + title, Level: level, RelatedKey: key,
	}
}

// gradingAttempts counts APNs alert attempts (Live Activity pushes use a different type).
func gradingAttempts(h *Hub) *int {
	n := 0
	h.push.traffic = func(key trafficKey, _ int64, _ time.Duration) {
		if key.route == "apns" && key.action == "attempt" {
			n++
		}
	}
	return &n
}

// moveGradingClock sets the clock setGradingClock made.
func moveGradingClock(h *Hub, at time.Time) {
	c, _ := gradingClocks.Load(h.push)
	c.(*atomic.Int64).Store(at.UnixNano())
}

var gradingClocks sync.Map

// setGradingClock points the pusher's clock at a fixed time behind an atomic: the background refresh reads it while the
// test moves it.
func setGradingClock(h *Hub, at time.Time) {
	var clock atomic.Int64
	clock.Store(at.UnixNano())
	h.push.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	gradingClocks.Store(h.push, &clock)
}

// gradingHub is a pusher with one directly-pushed device and an in-memory settings store, so the ln mode switch and the
// held-push list persist like hub_settings. The pusher is built with no store (device registration needs no
// database in tests); the settings store is attached before the ln-mode state loads.
func gradingHub(t *testing.T) (*Hub, *fakeAPNs) {
	t.Helper()
	f := &fakeAPNs{gone: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	store := newGradingStore()
	p := newPusher(t.TempDir(), nil, t.Logf)
	t.Cleanup(p.sends.Wait) // before srv.Close (cleanups run last first): a post still on its way logs to this test
	p.store = store
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	p.direct.Base = srv.URL
	p.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"})
	if err := p.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
		t.Fatal(err)
	}
	h := &Hub{push: p}
	h.push.quiesce = &h.quiesce
	setGradingClock(h, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	return h, f
}
func (s *gradingStore) SetDevicePrefs(context.Context, string, string, json.RawMessage) error {
	return nil
}
func (s *gradingStore) DeleteDeviceIfCurrent(context.Context, db.Device) (bool, error) {
	return true, nil
}
func (s *gradingStore) UpsertDevice(context.Context, db.Device) error { return nil }
func (s *gradingStore) Devices(context.Context) ([]db.Device, error)  { return nil, nil }
func (s *gradingStore) ReconcilePushDevices(context.Context, time.Time, time.Duration) (ret []db.PushDeviceRetirement, err error) {
	return nil, nil
}

// sentTable is a copy of the delivered-push rows.
func (s *gradingStore) sentTable() []db.PushSent {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	return slices.Clone(s.sentRows)
}
func (s *gradingStore) AdoptPushSentSetting(_ context.Context, key string, after time.Time, keep int) (int, bool, error) {
	s.mu.Lock()
	raw, ok := s.vals[key] // left where it is, like the database's row
	s.mu.Unlock()
	var entries []db.PushSent
	if ok {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return 0, false, err
		}
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	missing, behind := db.MergePushSentSetting(entries, s.sentRows, after, keep)
	return s.addRowsLocked(missing), behind, nil
}
func (s *gradingStore) PrunePushSent(_ context.Context, before time.Time, keep int) (int64, error) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	first := max(len(s.sentRows)-keep, 0)
	kept := []db.PushSent{}
	for i, e := range s.sentRows {
		if i >= first && e.At.After(before) {
			kept = append(kept, e)
		}
	}
	gone := len(s.sentRows) - len(kept)
	s.sentRows = kept
	return int64(gone), nil
}
func (s *gradingStore) PushSentAfter(_ context.Context, after time.Time, limit int) ([]db.PushSent, error) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	out := []db.PushSent{}
	for i := len(s.sentRows) - 1; i >= 0 && len(out) < limit; i-- {
		if s.sentRows[i].At.After(after) {
			out = append(out, s.sentRows[i])
		}
	}
	slices.Reverse(out)
	return out, nil
}
func (s *gradingStore) UpdatePushSentOutcome(_ context.Context, out db.PushSentOutcome) error {
	if out.PushID == "" {
		return errors.New("push sent outcome has no push id")
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	for i := range s.sentRows {
		if s.sentRows[i].ID == out.PushID {
			s.sentRows[i].Outcome = out.Outcome
			s.sentRows[i].AcceptedCount = out.AcceptedCount
			s.sentRows[i].RefusedCount = out.RefusedCount
			s.sentRows[i].UnknownCount = out.UnknownCount
			s.sentRows[i].LastErrorSummary = out.LastErrorSummary
			break
		}
	}
	return nil
}

// addRowsLocked appends the entries whose ID is not there yet, as the table's UNIQUE push_id with ON CONFLICT DO
// NOTHING does, and returns how many it added. sentMu is held.
func (s *gradingStore) addRowsLocked(entries []db.PushSent) int {
	have := map[string]bool{}
	for _, e := range s.sentRows {
		have[e.ID] = true
	}
	added := 0
	for _, e := range entries {
		if e.ID == "" {
			panic("push sent entry without an id")
		}
		if !have[e.ID] {
			have[e.ID] = true
			s.sentRows = append(s.sentRows, e)
			added++
		}
	}
	return added
}
func (s *gradingStore) AddPushSent(_ context.Context, entries []db.PushSent) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	s.addRowsLocked(entries)
	s.sentAdds++
	s.sentAddBytes += len(b)
	if s.landThenFail > 0 {
		s.landThenFail--
		return errors.New("timeout after commit")
	}
	return nil
}

func newGradingStore() *gradingStore {
	return &gradingStore{settingsStore: settingsStore{vals: map[string][]byte{}}}
}

// gradingStore is the in-memory settings store plus the device-table methods newPusher and setPrefs touch, and the
// delivered-push table (pushSentStore) kept as a slice with the same rules as internal/db/push_sent.go.
type gradingStore struct {
	settingsStore
	sentMu   sync.Mutex
	sentRows []db.PushSent
	// sentAdds counts AddPushSent calls and sentAddBytes the JSON size of the rows they carried: what one push writes.
	sentAdds     int
	sentAddBytes int
	// landThenFail makes that many AddPushSent calls keep their rows and still return an error, as a write the
	// database committed reports a timeout or a dropped connection.
	landThenFail int
}

// startPayload is startPayloadIn in the default language.
func startPayload(st FleetState, now time.Time, quiet bool) map[string]any {
	return startPayloadIn(i18n.Default, st, now, quiet)
}

// interactionPayload is interactionPayloadIn in the default language.
func interactionPayload(ix proto.Interaction, machine string) map[string]any {
	return interactionPayloadIn(i18n.Default, ix, machine)
}

func (p *Pusher) notifyDone(machineID, machine, sessionID, title, text string, wants func(NotifyPrefs) bool) {
	p.sendLocalized(func(l i18n.Lang) map[string]any { return donePayloadIn(l, machineID, machine, sessionID, title, text) }, "", wants)
}

// Shortcuts the push tests use. The hub itself pushes through Hub.notifyInteraction / Hub.notifyDone (notifyws.go)
// and stores settings with editPrefs; these build the same payloads and write the same rows.

// setPrefs stores a device's notification settings (also for a device that has not registered a token yet).
func (p *Pusher) setPrefs(id string, prefs NotifyPrefs) error { return p.setPrefsBy(id, "", prefs) }

func alertOf(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	return payload["aps"].(map[string]any)["alert"].(map[string]any)
}

func pushAskCard(labels ...string) proto.Interaction {
	q := proto.Question{Question: "Which library?", MultiSelect: true}
	for _, label := range labels {
		q.Options = append(q.Options, proto.QuestionOption{Label: label})
	}
	return proto.Interaction{ID: "ix_ask", MachineID: "m1", SessionID: "s1", Kind: proto.IxQuestion, Questions: []proto.Question{q}}
}

// setAttention makes the pusher read mode, in force for d from the pusher's clock (focus: immersive's matter).
func setAttention(h *Hub, mode string, d time.Duration, focus *assistantwire.AttentionFocus) {
	a := &assistantwire.Attention{Mode: mode, Until: h.push.now().Add(d), SetBy: assistantwire.AttentionByUser, Focus: focus}
	var mu sync.Mutex
	h.push.attention = func() *assistantwire.Attention { mu.Lock(); defer mu.Unlock(); return a }
}

// todoDecision is the assistant's decision push of to-do id, round asked, keyed by the to-do and reason.
func todoDecision(id string, asked time.Time, reason string) assistantwire.Notification {
	return assistantwire.Notification{ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyDecide, Subtitle: "Persona",
		Title: "结论：修登录崩溃", Body: "🤔 要你拍板：先灰度还是直接全量", Level: assistantwire.LevelP0,
		RelatedKey: assistantwire.TodoPushKey(id, reason),
		Todo:       &assistantwire.NotifyTodo{ID: id, AskedAt: asked, Recommend: "先灰度 10%"}}
}

func directHub(t *testing.T, f http.Handler) *Hub {
	h := newTestHub(t)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	h.push.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	h.push.direct.Base = srv.URL
	h.push.retryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok", Topic: "app.example"})
	return h
}

func card(id string) proto.Interaction {
	return proto.Interaction{ID: id, Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1", Summary: "ls"}
}

// okRelay answers every push the way the relay does when APNs took it.
var okRelay = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
})

// redirect points client's transport at a test server: a clone of the transport the client really uses (the default
// one when it names none), so every connection setting under test is kept, with dial replaced and the test
// certificate trusted.
func redirect(client *http.Client, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool) *http.Transport {
	base, _ := client.Transport.(*http.Transport)
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	tr := base.Clone()
	tr.Proxy = nil
	tr.DialContext = dial
	tr.TLSClientConfig = &tls.Config{RootCAs: roots}
	client.Transport = tr
	return tr
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

// testCert is httptest's certificate (valid for *.example.com) and the pool that trusts it.
func testCert(t testing.TB) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	return ts.TLS.Certificates[0], ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
}

func issueTestDeviceToken(t *testing.T, store Store, id, rawTok string) {
	t.Helper()
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID:   id,
		Name: "Phone " + id,
		Kind: "phone",
		Role: roleFull,
	}, hashToken(rawTok)); err != nil {
		t.Fatalf("CreateDeviceToken(%s): %v", id, err)
	}
}

func newPushRevokeTestHub(t *testing.T) (*Hub, *pushRevokeRaceStore) {
	t.Helper()
	h := newTestHub(t)
	store := &pushRevokeRaceStore{meshStore: newMeshStore()}
	h.store = store
	h.push.store = store
	h.push.web.store = store
	return h, store
}
func (s *deviceRows) DeleteDeviceIfCurrent(_ context.Context, expected db.Device) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.rows[expected.DeviceID]
	if !ok || current.APNSToken != expected.APNSToken || current.RelayURL != expected.RelayURL {
		return false, nil
	}
	delete(s.rows, expected.DeviceID)
	s.deletes++
	return true, nil
}
func (s *meshStore) DeleteDeviceIfCurrent(_ context.Context, expected db.Device) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.devices[expected.DeviceID]
	if !ok || current.APNSToken != expected.APNSToken || current.RelayURL != expected.RelayURL {
		return false, nil
	}
	delete(s.devices, expected.DeviceID)
	return true, nil
}

// gradingNotifyBusCall runs the real notify.request bus handler (the one an assistant process reaches over the wire) and
// returns its decoded answer, so the {ok, held, reason} JSON contract is covered end to end rather than mocked.
func gradingNotifyBusCall(t *testing.T, h *Hub, n assistantwire.Notification) map[string]any {
	t.Helper()
	raw, err := json.Marshal(assistantwire.NotifyRequest{Notification: n})
	if err != nil {
		t.Fatal(err)
	}
	out, err := busMethods[assistantwire.MethodNotify](h, context.Background(), nil, raw)
	if err != nil {
		t.Fatalf("notify.request: %v", err)
	}
	reply, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal(reply, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func newPublisherWithProgram(t *testing.T, version string, build int64, program string, edit func(*update.Manifest)) *fakePublisher {
	t.Helper()
	p := &fakePublisher{script: []byte(program)}
	gz := gz(p.script)
	outer, inner := sha256.Sum256(gz), sha256.Sum256(p.script)
	name := "personad-" + runtime.GOOS + "-" + runtime.GOARCH + ".gz"
	m := update.Manifest{Version: version, Build: build, Protocol: proto.Protocol, Released: time.Now().UTC().Truncate(time.Second),
		Files: map[string]update.File{runtime.GOOS + "-" + runtime.GOARCH: {Name: name, Size: int64(len(gz)),
			SHA256: hex.EncodeToString(outer[:]), BinarySHA256: hex.EncodeToString(inner[:])}}}
	edit(&m)
	// The fixture is a release of the binary under test: a core-only hub reads and accepts only the core feed.
	m.Edition = update.ThisEdition.Marker()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	file := m.Files[plat]
	if update.ThisEdition.Marker() != "" {
		file.Served = update.ThisEdition.Served(file.Name)
	}
	m.Files[plat] = file
	data, _ := json.Marshal(m)
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.asked != nil {
			p.asked(r.URL.Path)
		}
		switch r.URL.Path {
		case testFeedPath():
			w.Write(data)
		case "/dl/" + file.Remote():
			if p.corrupt {
				w.Write(bytes.Repeat([]byte{0}, len(gz)))
				return
			}
			w.Write(gz)
		default:
			if b, ok := p.extra[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// newPublisherWith is newPublisher with the manifest changed first (its commit and ancestors).
func newPublisherWith(t *testing.T, version string, build int64, edit func(*update.Manifest)) *fakePublisher {
	t.Helper()
	program := fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build %d'\n", version, build)
	return newPublisherWithProgram(t, version, build, program, edit)
}

func testFeedPath() string {
	return "/dl/" + update.FeedName(update.ThisEdition)
}

func newPublisher(t *testing.T, version string, build int64) *fakePublisher {
	return newPublisherWith(t, version, build, func(*update.Manifest) {})
}

// fakePublisher serves a release whose binary is a shell script answering `version -v` as the real one does.
type fakePublisher struct {
	srv     *httptest.Server
	corrupt bool // serve another file than the one in the manifest
	script  []byte
	extra   map[string][]byte // more downloads by path (a program's)
	asked   func(path string) // every request's path, if set (tests that count downloads)
}

// getUpdate is GET /api/v1/hub/update as the app reads it: the view and the raw fields.
func getUpdate(t *testing.T, u *updater) (updateView, map[string]any) {
	t.Helper()
	api := http.NewServeMux()
	u.routes(api)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/hub/update = %d: %s", w.Code, w.Body.String())
	}
	var v updateView
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	return v, raw
}

// Most startup fixtures expect recovery to complete without an error.
func bootUpdater(t *testing.T, u *updater) bool {
	t.Helper()
	pending, err := u.boot()
	if err != nil {
		t.Fatal(err)
	}
	return pending
}

func (s *updateSettingsErrorStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.settingsStore.PutSetting(ctx, key, value)
}

func (s *updateSettingsErrorStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.reads++
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.readErr != nil {
		// A decoding failure can leave the destination partially populated.
		out.(*updateSettings).Bad = []int64{999}
		return false, s.readErr
	}
	return s.settingsStore.Setting(ctx, key, out)
}

type updateSettingsErrorStore struct {
	settingsStore
	readErr  error
	writeErr error
	reads    int
}

func (l *syncLog) about(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			n++
		}
	}
	return n
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSpace(string(p)))
	return len(p), nil
}

// syncLog collects the hub's log lines.
type syncLog struct {
	mu    sync.Mutex
	lines []string
}

func doArtifactNodeReq(t *testing.T, n *artifactMeshNode, host, method, path, tok, contentType string, body []byte, extraHeaders map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, n.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	if tok != "" {
		req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	client := n.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body %s %s: %v", method, path, err)
	}
	return resp, raw
}

func (n *artifactMeshNode) stop() {
	n.h.stopPeerLinks()
	n.cancel()
	n.srv.CloseClientConnections()
	n.srv.Close()
}

type artifactMeshNode struct {
	h      *Hub
	srv    *httptest.Server
	cancel context.CancelFunc
}

// wake is wakeDevices's push sent to every device but a Mac.
func (p *Pusher) wake(reason string) {
	p.sendAs(map[string]any{"aps": map[string]any{"content-available": 1}, "persona_wake": reason, compat.WakeField: reason}, "", "background", "5",
		func(d Device) bool { return d.Kind != kindMac })
}

func (p *Pusher) notifyInteraction(ix proto.Interaction, machine string) {
	p.sendLocalized(func(l i18n.Lang) map[string]any { return interactionPayloadIn(l, ix, machine) }, ix.ID, func(p NotifyPrefs) bool { return p.Input })
}
func (s *pushRevokeRaceStore) DeleteDevice(ctx context.Context, id string) error {
	s.mu.Lock()
	hook := s.onDeleteHook
	s.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return s.meshStore.DeleteDevice(ctx, id)
}
func (s *pushRevokeRaceStore) PutSetting(ctx context.Context, key string, v any) error {
	s.mu.Lock()
	hook := s.onPutSetting
	s.mu.Unlock()
	if hook != nil {
		if err := hook(key); err != nil {
			return err
		}
	}
	return s.meshStore.PutSetting(ctx, key, v)
}
func (s *pushRevokeRaceStore) SetDevicePrefs(ctx context.Context, id, credential string, prefs json.RawMessage) error {
	s.mu.Lock()
	hook := s.onSetPrefs
	s.mu.Unlock()
	if hook != nil {
		if err := hook(id, credential); err != nil {
			return err
		}
	}
	return s.meshStore.SetDevicePrefs(ctx, id, credential, prefs)
}
func (s *pushRevokeRaceStore) UpsertDevice(ctx context.Context, d db.Device) error {
	s.mu.Lock()
	hook := s.onUpsert
	s.mu.Unlock()
	if hook != nil {
		if err := hook(d); err != nil {
			return err
		}
	}
	return s.meshStore.UpsertDevice(ctx, d)
}

type pushRevokeRaceStore struct {
	*meshStore
	mu           sync.Mutex
	onUpsert     func(db.Device) error
	onSetPrefs   func(id, credential string) error
	onPutSetting func(key string) error
	onDeleteHook func(id string)
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("timed out waiting for %s", desc)
}
func (s *deviceRows) ReconcilePushDevices(context.Context, time.Time, time.Duration) ([]db.PushDeviceRetirement, error) {
	return nil, nil
}
func (s *deviceRows) Devices(context.Context) ([]db.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []db.Device
	for _, d := range s.rows {
		rows = append(rows, d)
	}
	return rows, nil
}

// Unrelated fixtures do not model retirement; the lifecycle and SQL tests do.
func (s *meshStore) ReconcilePushDevices(context.Context, time.Time, time.Duration) ([]db.PushDeviceRetirement, error) {
	return nil, nil
}
func (s *deviceRows) PutSetting(context.Context, string, any) error      { return nil }
func (s *deviceRows) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }
func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// pipeListener is an in-memory listener: synctest needs connections whose blocked reads it can see (net.Pipe), which
// loopback sockets are not.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (s *settingsStore) PrunePushGradingLayer(_ context.Context, key, manager string, keepSources []string) (bool, error) {
	if manager == "" {
		return false, errors.New("push grading layer prune requires a manager")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if current["manager"] != manager {
		return false, nil
	}
	src, _ := current["source"].(string)
	for _, keep := range keepSources {
		if src == keep {
			return false, nil
		}
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) ClearPushGradingLayer(_ context.Context, key, manager, source string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if manager != "" && current["manager"] != manager {
		return false, nil
	}
	if source != "" && current["source"] != source {
		return false, nil
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) DeletePushGradingLayer(_ context.Context, _, key, _, manager, source string, revision int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	if current["manager"] != manager || current["source"] != source || revision > 0 && int64(current["revision"].(float64)) != revision {
		return false, nil
	}
	delete(s.vals, key)
	return true, nil
}

func (s *settingsStore) PutPushGradingLayer(_ context.Context, _, key, _, manager, source string, value any, out any) (bool, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var current map[string]any
	if existing, ok := s.vals[key]; ok {
		if err := json.Unmarshal(existing, &current); err != nil {
			return false, err
		}
		if current["manager"] != manager || current["source"] != source {
			return false, nil
		}
	}
	revision := 1
	if current != nil {
		revision = int(current["revision"].(float64)) + 1
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return false, err
	}
	object["revision"] = revision
	raw, err = json.Marshal(object)
	if err != nil {
		return false, err
	}
	s.vals[key] = raw
	s.puts++
	if out != nil {
		return true, json.Unmarshal(raw, out)
	}
	return true, nil
}

func (s *settingsStore) SetPushGradingSwitch(_ context.Context, baseKey, mirrorKey string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if raw, ok := s.vals[baseKey]; ok {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		obj["enabled"] = enabled
		updated, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		s.vals[baseKey] = updated
	}
	rawSwitch, _ := json.Marshal(enabled)
	s.vals[mirrorKey] = rawSwitch
	s.puts++
	return nil
}

func (s *settingsStore) PutPushGradingBase(_ context.Context, baseKey, _, mirrorKey string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var base struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &base); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vals[baseKey] = raw
	if base.Enabled != nil {
		raw, _ := json.Marshal(*base.Enabled)
		s.vals[mirrorKey] = raw
	}
	s.puts++
	return nil
}

func (s *settingsStore) Settings(_ context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, key := range keys {
		if raw, ok := s.vals[key]; ok {
			out[key] = append(json.RawMessage(nil), raw...)
		}
	}
	return out, nil
}
