package link

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

// keepStatus is what `persona-link run` does with every status: link.status.json, which RequestRename reads.
func keepStatus(t *testing.T, path string, ch chan Status) Options {
	t.Helper()
	return Options{Path: path, Status: func(s Status) {
		_ = WriteStatus(path, SavedStatus{Status: s, PID: os.Getpid(), Updated: time.Now()})
		trySend(ch, s)
	}}
}

// The hub says what it calls this computer: link.json keeps it, the status shows it, and a rename asked here goes
// to the hub over the link and comes back with the hub's answer.
func startRenameRun(t *testing.T, path string, srv *httptest.Server) chan Status {
	t.Helper()
	release, err := LockRun(path) // as the running persona-link holds it
	requireNoError(t, err)
	t.Cleanup(release)
	ch := make(chan Status, 256)
	o := keepStatus(t, path, ch)
	saveTestConfig(t, path, Config{Machine: "laptop", FP: pinOf(srv), Token: "jd_x", Endpoints: []Endpoint{{URL: srv.URL, Kind: "lan"}}})
	cancel, done := startTestRun(o)
	t.Cleanup(func() { cancel(); <-done })
	return ch
}

func TestRenameThroughTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := make(chan Message, 4)
		srv, _ := memoryFakeHub(t, func(c *websocket.Conn) {
			sendJSON(t, c, `{"type":"endpoints","hub_name":"\u5bb6\u91cc","machine_name":"Laptop"}`)
			for {
				_, b, err := c.Read(context.Background())
				if err != nil {
					return
				}
				var m Message
				if json.Unmarshal(b, &m) != nil || m.Type != "rename" {
					continue
				}
				asked <- m
				if m.MachineName == "bad" {
					sendJSON(t, c, `{"type":"renamed","id":"`+m.ID+`","code":"pending","error":"confirm it first"}`)
					continue
				}
				sendJSON(t, c, `{"type":"renamed","id":"`+m.ID+`","machine_name":"`+m.MachineName+`"}`)
				sendJSON(t, c, `{"type":"endpoints","hub_name":"\u5bb6\u91cc","machine_name":"`+m.MachineName+`"}`)
			}
		})
		path := newConfigPath(t)
		ch := startRenameRun(t, path, srv)
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.MachineName == "Laptop" })
		if c, _ := Load(path); c.MachineName != "Laptop" {
			t.Fatalf("link.json keeps %q", c.MachineName)
		}

		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rcancel()
		got, err := RequestRename(rctx, path, "  Studio  ")
		requireThat(t, err == nil && got == "Studio", "%q %v", got, err)
		if m := <-asked; m.MachineName != "Studio" || m.ID == "" {
			t.Fatalf("the hub was asked %+v", m)
		}
		waitFor(t, ch, func(s Status) bool { return s.MachineName == "Studio" })
		if c, _ := Load(path); c.MachineName != "Studio" {
			t.Fatalf("link.json keeps %q", c.MachineName)
		}

		_, err = RequestRename(rctx, path, "bad")
		var re *RenameError
		requireThat(t, errors.As(err, &re) && re.Code == RenamePending && strings.Contains(re.Text("en"), "Confirm"), "refused: %v", err)
		if _, err := RequestRename(rctx, path, strings.Repeat("x", 41)); !errors.As(err, &re) || re.Code != RenameInvalidName {
			t.Fatalf("too long: %v", err)
		}
	})
}

// A rename asked while nothing runs, or with a hub that never said what it calls this computer, is refused at once.
func TestRenameWithoutAHubThatRenames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := newConfigPath(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var re *RenameError
		if _, err := RequestRename(ctx, path, "x"); !errors.As(err, &re) || re.Code != RenameNotRunning {
			t.Fatalf("nothing running: %v", err)
		}

		srv, _ := memoryFakeHub(t, func(c *websocket.Conn) {
			sendJSON(t, c, `{"type":"endpoints","hub_name":"\u65e7\u7684"}`)
			drainTestLink(context.Background(), c)
		})
		ch := startRenameRun(t, path, srv)
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.HubName == "\u65e7\u7684" })
		if _, err := RequestRename(ctx, path, "x"); !errors.As(err, &re) || re.Code != RenameUnsupported {
			t.Fatalf("an older hub: %v", err)
		}
	})
}

// A rename left from long ago is not taken.
func TestAStaleRenameIsDropped(t *testing.T) {
	path := newConfigPath(t)
	b, _ := json.Marshal(renameRequest{ID: "old", Name: "x", At: time.Now().Add(-time.Hour)})
	requireNoError(t, os.WriteFile(RenamePath(path), b, 0o600))
	_, ok := takeRename(path, time.Now())
	requireThat(t, !ok, "a stale rename was taken")
	if _, err := os.Stat(RenamePath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a stale rename stays")
	}
}
