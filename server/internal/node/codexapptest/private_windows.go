package codexapptest

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
	"github.com/tailscale/go-winio"
)

type PrivateRequest func(string, map[string]any) (map[string]any, error)
type PrivateGate struct {
	Home          string
	Send          PrivateRequest
	Quiet, Marked func() bool
	Mark          func()
}

func CheckPrivateGate(t *testing.T, newID func() string, setup func(*testing.T, string, string, string) PrivateGate) {
	if !focusbox.Available {
		t.Skip("requires focuslab")
	}
	for _, kind := range []string{"loaded", "unloaded", "absent"} {
		t.Run(kind, func(t *testing.T) {
			id, other, dir := newID(), newID(), t.TempDir()
			n := setup(t, kind, id, other)
			s := focusbox.Open(dir)
			if err := s.Init(focusbox.Target{Session: id, Home: n.Home, Thread: id}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)
			if r, err := n.Send("session.focus", map[string]any{"session_id": other, "action": "status"}); err != nil || r["bound"] != false {
				t.Fatal(r, err)
			}
			if _, err := n.Send("session.focus", map[string]any{"session_id": other, "action": "hold", "id": "x", "text": "wrong", "revision": "0"}); err == nil {
				t.Fatal("wrong chat")
			}
			p := map[string]any{"session_id": id, "client_msg_id": "m", "owner_input": true, "text": "private"}
			for i := 0; i < 2; i++ {
				r, e := n.Send("session.send", p)
				if e != nil || r["focus_state"] != "held" || r["queued"] != false || r["waits_on_computer"] != true {
					t.Fatal(r, e)
				}
			}
			for field, value := range map[string]any{
				"content_taint":       map[string]any{"source_class": "web"},
				"clear_content_taint": true,
			} {
				p[field] = value
				if _, e := n.Send("session.send", p); e == nil {
					t.Fatal("unsupported provenance", field)
				}
				delete(p, field)
			}
			for _, field := range []string{"steer", "owner_input", "text", "client_msg_id"} {
				v := p[field]
				p[field] = map[string]any{"steer": true, "owner_input": false, "text": "different", "client_msg_id": ""}[field]
				if _, e := n.Send("session.send", p); e == nil {
					t.Fatal(field)
				}
				if v == nil {
					delete(p, field)
				} else {
					p[field] = v
				}
			}
			b, e := s.Read()
			if e != nil || len(b.Rows) != 1 || !n.Quiet() {
				t.Fatal("privacy leak", e)
			}
			if st, e := s.Act("m", "cancel", nil); e != nil || st != "cancelled" {
				t.Fatal(st, e)
			}
			if _, e := n.Send("session.send", p); e == nil {
				t.Fatal("cancelled ID reused")
			}
			p["client_msg_id"] = "new"
			p["OWNER_INPUT"] = true
			if _, e := n.Send("session.send", p); e == nil {
				t.Fatal("ambiguous owner")
			}
			n.Mark()
			if !n.Marked() {
				t.Fatal("missing session provenance fixture")
			}
			b, e = s.Read()
			if e != nil {
				t.Fatal(e)
			}
			_, e = n.Send("session.focus", map[string]any{"session_id": id, "action": "hold", "text": "private", "id": "next", "revision": fmt.Sprint(b.Revision)})
			if e == nil {
				t.Fatal("marked session accepted a private hold")
			}
			after, e := s.Read()
			if e != nil || b.Revision != after.Revision || !n.Marked() {
				t.Fatal("provenance or state changed")
			}
		})
	}
}

func CheckPrivateNative(t *testing.T, newID func() string, validID func(string) bool, querySQLite func(context.Context, string, string, any) error, maybeDelivered func(error) bool,
	start func(context.Context, string, string, string) (focusbox.Call, func()), isolate func(string, string), bind func(string, string) (PrivateRequest, focusbox.Client)) {
	if !focusbox.Available {
		t.Skip("requires focuslab")
	}
	cli := os.Getenv("FOCUS_TEST_EXE")
	if cli == "" {
		t.Skip("explicit bundled test CLI required")
	}
	base := t.TempDir()
	home := filepath.Join(base, ".codex")
	if e := os.Mkdir(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("USERPROFILE", base)
	t.Setenv("HOME", base)
	t.Setenv("CODEX_HOME", home)

	isolate(home, cli)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	call, closeSeed := start(ctx, cli, home, base)
	var seed struct{ Thread struct{ ID string } }
	if e := call(ctx, "thread/start", map[string]any{"cwd": base}, &seed); e != nil {
		closeSeed()
		t.Fatal(e)
	}
	id := seed.Thread.ID
	e := call(ctx, "thread/name/set", map[string]any{"threadId": id, "name": "Isolated focus test"}, nil)
	closeSeed()
	if e != nil || !validID(id) {
		t.Fatal("seed", e)
	}
	if e = os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	st := focusbox.Open(dir)
	target := focusbox.Target{Session: id, Home: home, Thread: id}
	if e = st.Init(target); e != nil {
		t.Fatal(e)
	}
	mid := newID()
	t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)

	send, client := bind(home, id)
	p := map[string]any{"session_id": id, "client_msg_id": mid, "owner_input": true, "text": "lab only"}
	if r, err := send("session.send", p); err != nil || r["focus_state"] != "held" {
		t.Fatal("hold", r, err)
	}
	var counts []struct{ N int }
	if err := querySQLite(ctx, filepath.Join(home, "queue_1.sqlite"), "SELECT count(*) AS n FROM queued_items", &counts); err != nil || len(counts) != 1 || counts[0].N != 0 {
		t.Fatal("premature submission", err)
	}
	control := func(action string) map[string]any {
		b, err := st.Read()
		if err != nil {
			t.Fatal(err)
		}
		r, err := send("session.focus", map[string]any{"session_id": id, "action": action, "revision": fmt.Sprint(b.Revision), "id": mid})
		if err != nil || r["session"] != id {
			t.Fatal(action, r, err)
		}
		return r
	}
	for _, action := range []string{"status", "release-once", "check"} {
		r := control(action)
		expected := "queued"
		if action == "status" {
			expected = "held"
		}
		row := r["rows"].([]any)[0].(map[string]any)
		if row["state"] != expected || len(row) != 2 {
			t.Fatal(action, row)
		}
	}
	if _, e := send("session.focus", map[string]any{"session_id": id, "action": "release-once", "id": mid, "revision": control("status")["revision"]}); e == nil {
		t.Fatal("duplicate release")
	}
	// No real consumer: remove the synthetic item, history is tested independently.

	call, closeQueue := start(ctx, cli, home, base)
	defer closeQueue()
	var page struct {
		Data []struct{ ID, ClientUserMessageID string }
	}
	if e = call(ctx, "thread/queue/list", map[string]any{"threadId": id}, &page); e != nil || len(page.Data) != 1 || page.Data[0].ClientUserMessageID != mid {
		t.Fatal("queue count or identity", e)
	}
	if e = call(ctx, "thread/queue/delete", map[string]any{"threadId": id, "queuedSubmissionId": page.Data[0].ID}, nil); e != nil {
		t.Fatal(e)
	}
	tx := focusbox.NewNative(ctx, call, client)
	if state, e := st.Act(mid, "check", tx); e != nil || state != "unknown" {
		t.Fatal(state, e)
	}
	if _, e = st.Act(mid, "release-once", tx); e == nil {
		t.Fatal("replayed unknown")
	}
	if _, e = send("session.send", p); e == nil || !maybeDelivered(e) {
		t.Fatal("unknown replay not surfaced", e)
	}
}

// The Codex App's bus on Windows is the named pipe \\.\pipe\codex-ipc (codex_desktop_windows.go). Tests serve a fake
// one under a name of their own (codexDesktopPipe): none may reach the user's App.

var fakePipeSeq atomic.Int64

// PipeName is a pipe name no other test, nor the App, serves.
func PipeName() string {
	return fmt.Sprintf(`\\.\pipe\persona-test-codex-ipc-%d-%d`, os.Getpid(), fakePipeSeq.Add(1))
}

// ListenBus serves a fake App bus where the App on Windows does: a named pipe, one per session — here one
// per test — with the App's home elsewhere. Its buffers are libuv's (the App is Node): with go-winio's default of none,
// a write waits for the other side to read, and the bus's question after initialize deadlocks with the next request.
func ListenBus(t *testing.T, useCodexPipe func(*testing.T, string)) (home string, l net.Listener) {
	t.Helper()
	name := PipeName()
	l, err := winio.ListenPipe(name, &winio.PipeConfig{InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	useCodexPipe(t, name)
	home = filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, l
}
