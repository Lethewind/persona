package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/codec"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestSettings(t *testing.T) {
	for _, bad := range []string{`{"listen":"0.0.0.0:5000"}`, `{"listen":"[::1]:18790"}`, `{"listen":"localhost:80"}`, `{"listen":"127.0.0.1:65536"}`, `{"max_sessions":9}`, `{"max_sessions":false}`, `{"max_sessions":0}`, `{"quality":"1080"}`, `{"pack_path":"relative"}`, `{"openh264_path":"lib.so"}`} {
		if _, err := parseSettings([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	c, err := parseSettings([]byte(`{"listen":"localhost:3210"}`))
	if err != nil || c.Listen != "127.0.0.1:3210" || c.Quality != "auto" || c.Max != 4 || !c.Enabled {
		t.Fatal(c, err)
	}
}
func testService(t testing.TB) *service {
	t.Helper()
	d := t.TempDir()
	st, err := store.New(d, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := parseSettings(nil)
	a := &app{ctx: t.Context(), cfg: cfg, data: d}
	s := &service{app: a, store: st, calls: map[string]*session{}, started: time.Now(), key: "test-only"}
	if _, err = s.refresh(false); err != nil {
		t.Fatal(err)
	}
	a.set("ready", "engine", "", s)
	return s
}
func TestPosterAndAccess(t *testing.T) {
	s := testService(t)
	contract := s.app.routes(false)
	mgmt := s.app.routes(true)
	req := func(h http.Handler, path, role, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if role != "" {
			r.Header.Set("X-Persona-Role", role)
		}
		if role == "full" {
			r.Header.Set("Authorization", "Bearer test-only")
		}
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if req(contract, "/launch/poster?token=test-only", "", "").Code != 401 || req(mgmt, "/service", "guest", "").Code != 403 || req(contract, "/service", "full", "").Code != 404 {
		t.Fatal("authorization")
	}
	path := "/launch/poster?width=448&height=768"
	w := req(contract, path, "full", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Body.Len() == 0 {
		t.Fatal(w.Code)
	}
	if req(contract, path, "full", "W/"+w.Header().Get("ETag")).Code != 304 {
		t.Fatal("weak match")
	}
	if req(mgmt, "/launch/poster?avatar_id=absent", "full", "").Code != 404 {
		t.Fatal("unknown pack")
	}
	if req(mgmt, "/status", "full", "").Code != 200 {
		t.Fatal("status")
	}
	if got := s.active.Load().pack.Frame(448. / 768); got != [4]int{0, 48, 768, 1317} {
		t.Fatal(got)
	}
}
func TestNotReady(t *testing.T) {
	a := &app{ctx: t.Context()}
	a.set("error", "openh264", "OpenH264 SHA-256 mismatch", nil)
	for _, mgmt := range []bool{false, true} {
		h := a.routes(mgmt)
		for path, code := range map[string]int{"/health": 200, "/launch": 503} {
			method := "GET"
			if path == "/launch" {
				method = "POST"
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code != code || !strings.Contains(w.Body.String(), "SHA-256 mismatch") {
				t.Fatalf("%s %s", path, w.Body.String())
			}
		}
	}
}
func TestProtocol(t *testing.T) {
	d := t.TempDir()
	socket := filepath.Join(d, "a.sock")
	if len(socket) >= 104 {
		t.Skip("unix path too long")
	}
	t.Setenv("PERSONA_EXTENSION_SOCKET", socket)
	in, rpc := io.Pipe()
	out, writer := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer in.Close()
	defer out.Close()
	go func() { _ = ext.Serve(ctx, in, writer, program()); writer.Close() }()
	dec := json.NewDecoder(out)
	send := func(method string, p Doc) Doc {
		t.Helper()
		if err := json.NewEncoder(rpc).Encode(Doc{"id": "1", "method": method, "params": p}); err != nil {
			t.Fatal(err)
		}
		for {
			var msg Doc
			if err := dec.Decode(&msg); err != nil {
				t.Fatal(err)
			}
			if msg["id"] == nil {
				continue
			}
			return msg
		}
	}
	if m := send("manifest", nil)["result"].(Doc); m["id"] != "avatar2d" || m["icon"] != nil || m["tags"] != nil {
		t.Fatal("manifest")
	}
	if send("ping", nil)["error"] == nil {
		t.Fatal("ping before initialization")
	}
	init := send("initialize", Doc{"protocol": 1, "extension": Doc{"id": "avatar2d", "data_dir": d}, "config": Doc{"listen": "invalid"}})
	if init["error"] != nil {
		t.Fatal(init)
	}
	if msg := send("ping", nil); msg["error"] != nil {
		t.Fatal(msg)
	}
	if res := send("settings.check", Doc{"config": Doc{"quality": "100"}})["result"].(Doc); res["ok"] != false {
		t.Fatal(res)
	}
	msg := send("mcp_tools.call", Doc{"contribution": "avatar2d_status"})
	if !strings.Contains(fmt.Sprint(msg), codec.Notice) {
		t.Fatal(msg)
	}
	rpc.Close()
}
func TestClear(t *testing.T) {
	pcm := make([]byte, 6)
	i420(pcm, bytes.Repeat([]byte{255, 255, 255, 255}, 4), 2, 2)
	if !bytes.Equal(pcm, []byte{235, 235, 235, 235, 128, 128}) {
		t.Fatal(pcm)
	}
	cfg, _ := parseSettings(nil)
	cfg.Enabled = false
	_, err := codec.Load(t.Context(), t.TempDir(), "", cfg.Enabled)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatal(err)
	}
}
func TestKeyPersists(t *testing.T) {
	d := t.TempDir()
	a, e := serviceKey(d)
	b, f := serviceKey(d)
	if e != nil || f != nil || len(a) != 64 || a != b {
		t.Fatal("key was not persisted")
	}
	st, err := os.Stat(filepath.Join(d, "keys", "service.key"))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
}
func BenchmarkRender(b *testing.B) {
	s := testService(b)
	p := s.active.Load()
	v, err := p.view(448, 768)
	if err != nil {
		b.Fatal(err)
	}
	r := rig.NewRenderer(v.pack)
	a := rig.NewAnimator(v.pack, 25, 91, 0)
	yuv := make([]byte, 448*768*3/2)
	a.ReplyStarted()
	for b.Loop() {
		i420(yuv, r.Render(a.Step("A", .6)).Pix, 448, 768)
	}
}
