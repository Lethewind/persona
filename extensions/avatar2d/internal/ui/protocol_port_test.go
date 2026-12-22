package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPortShortIDMatchesPythonHashlib(t *testing.T) {
	// sha256(pack_id.encode("utf-8")).hexdigest()[:12], computed independently.
	cases := map[string]string{
		"geo":       "e81935fb8643",
		"geo-night": "b1230b58b662",
		"local-geo": "144b784d7690",
		"x":         "2d711642b726",
	}
	for id, want := range cases {
		if got := shortID(id); got != want {
			t.Fatalf("shortID(%q) = %s, want %s", id, got, want)
		}
	}
}

func TestPortNoticeIsExactCiscoText(t *testing.T) {
	if OpenH264Notice != "OpenH264 Video Codec provided by Cisco Systems, Inc." {
		t.Fatalf("notice drifted: %q", OpenH264Notice)
	}
}

// -- a real HTTP-over-unix-socket Backend used only by the protocol test.

type portSocketCall struct {
	method string
	target string
	body   Doc
}

type portSocketServer struct {
	mu    sync.Mutex
	calls []portSocketCall
}

func (s *portSocketServer) handler() http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, Doc{
			"state": "ready", "sessions": 0, "max_sessions": 4, "pack": "geo", "version": 2,
			"active":  Doc{"pack": "geo", "label": "Geo", "version": 2},
			"quality": Doc{"pick": 512},
			"library": Doc{"bytes": 1, "limit": 100},
		})
	})
	mux.HandleFunc("/packs", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var b Doc
		_ = json.Unmarshal(body, &b)
		s.mu.Lock()
		s.calls = append(s.calls, portSocketCall{r.Method, r.URL.RequestURI(), b})
		s.mu.Unlock()
		if r.URL.Query().Get("versions") == "1" {
			write(w, 200, Doc{"packs": []any{Doc{"id": "geo", "versions": []any{2}}}, "pack_path": false})
			return
		}
		write(w, 200, Doc{"packs": []any{Doc{"id": "geo", "active": true}}, "pack_path": false})
	})
	mux.HandleFunc("/active", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var b Doc
		_ = json.Unmarshal(body, &b)
		s.mu.Lock()
		s.calls = append(s.calls, portSocketCall{r.Method, r.URL.RequestURI(), b})
		s.mu.Unlock()
		write(w, 200, Doc{"pack": b["pack"], "when": b["when"]})
	})
	mux.HandleFunc("/packs/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, portSocketCall{r.Method, r.URL.RequestURI(), nil})
		s.mu.Unlock()
		if r.Method == http.MethodDelete {
			write(w, 200, Doc{"deleted": "geo"})
			return
		}
		write(w, 200, Doc{"id": "geo", "label": "Geo"})
	})
	return mux
}

type portSocketBackend struct {
	socket   string
	status   Doc
	settings Doc
	retried  int
}

func (b *portSocketBackend) Status() Doc   { return b.status }
func (b *portSocketBackend) Ready() bool   { return true }
func (b *portSocketBackend) Retry()        { b.retried++ }
func (b *portSocketBackend) Invalidate()   {}
func (b *portSocketBackend) Settings() Doc { return b.settings }

func (b *portSocketBackend) Request(method, path string, body Doc) (Doc, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, "unix", b.socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://avatar2d"+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &RequestError{Status: 0, Code: "unreachable", Message: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil {
		return nil, err
	}
	var doc Doc
	_ = json.Unmarshal(raw, &doc)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code, _ := doc["error"].(string)
		msg, _ := doc["message"].(string)
		return nil, &RequestError{Status: resp.StatusCode, Code: code, Message: msg}
	}
	return doc, nil
}

func TestPortSocketProtocolMapping(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "mgmt.sock")
	if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &portSocketServer{}
	httpSrv := &http.Server{Handler: srv.handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Shutdown(context.Background()) }()

	backend := &portSocketBackend{
		socket:   sockPath,
		status:   Doc{"state": "ready", "message": "运行中。", "openh264": Doc{"state": "ready"}},
		settings: Doc{"listen": "127.0.0.1:18790", "quality": "auto", "pack_path": ""},
	}

	// Render lists through real GET /status + GET /packs.
	viewRes, err := Handle(backend, "ui.render", Doc{"contribution": ID, "state": ""})
	if err != nil {
		t.Fatal(err)
	}
	portCheckView(t, viewRes.(Doc))

	// Activate maps to PUT /active with the mgmt body shape.
	actRes, err := Handle(backend, "ui.action", Doc{"contribution": ID, "action": "activate:" + shortID("geo")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := actRes.(Doc)["toast"]; !ok {
		t.Fatal("activate should toast")
	}
	// Delete maps to DELETE /packs/{id}.
	delRes, err := Handle(backend, "ui.action", Doc{"contribution": ID, "action": "delete:" + shortID("geo")})
	if err != nil {
		t.Fatal(err)
	}
	_ = delRes

	// Packs tool with versions maps to GET /packs?versions=1.
	_, err = Handle(backend, "mcp_tools.call", Doc{
		"contribution": PacksTool, "args": Doc{"versions": true}})
	if err != nil {
		t.Fatal(err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	var sawActivate, sawDelete, sawVersions bool
	for _, c := range srv.calls {
		if c.method == http.MethodPut && c.target == "/active" {
			sawActivate = true
			if c.body["pack"] != "geo" || c.body["when"] != "next_call" {
				t.Fatalf("activate body = %v", c.body)
			}
		}
		if c.method == http.MethodDelete && strings.HasPrefix(c.target, "/packs/") {
			sawDelete = true
		}
		if c.method == http.MethodGet && c.target == "/packs?versions=1" {
			sawVersions = true
		}
	}
	if !sawActivate || !sawDelete || !sawVersions {
		t.Fatalf("missing mappings: activate=%v delete=%v versions=%v calls=%+v",
			sawActivate, sawDelete, sawVersions, srv.calls)
	}
}
