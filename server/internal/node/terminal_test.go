package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeObserveHerdr answers pane layout with an 80×24 pane and streams a whole frame and two diffs, then ends.
func fakeObserveHerdr(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "herdr")
	script := `#!/bin/sh
case "$1 $2" in
"pane layout") echo '{"result":{"layout":{"panes":[{"pane_id":"w1:p1","rect":{"width":80,"height":24}}]}}}' ;;
"terminal session")
  [ "$4" = "--help" ] && exit 0
  echo '{"type":"terminal.frame","seq":1,"full":true,"width":80,"height":24,"encoding":"ansi","bytes":"RlVMTA=="}'
  echo '{"type":"terminal.frame","seq":2,"full":false,"width":80,"height":24,"encoding":"ansi","bytes":"ZDE="}'
  echo '{"type":"terminal.frame","seq":3,"full":false,"width":80,"height":24,"encoding":"ansi","bytes":"ZDI="}'
  sleep 0.3 ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

type termEvent struct {
	Event     string `json:"-"`
	SessionID string `json:"session_id"`
	Epoch     string `json:"epoch"`
	Seq       int    `json:"seq"`
	Full      bool   `json:"full"`
	Cols      int    `json:"cols"`
	Data      string `json:"data"`
	Error     string `json:"error"`
	Control   bool   `json:"control"`
	Taken     bool   `json:"taken"`
	TakenBack bool   `json:"taken_back"`
}

func TestTerminalWatchStreamsFramesAndStartsOver(t *testing.T) {
	n := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, nil), state: newState(),
		hosts: herdrHosts(&herdr.Client{Bin: fakeObserveHerdr(t)})}
	// A host pane may have been resumed from the assistant's working directory.
	n.state.put("s1", sessionState{Cwd: filepath.Join(t.TempDir(), ".persona", "assistant")})
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var got []termEvent
	hub.OnEvent = func(event string, params json.RawMessage) {
		var e termEvent
		_ = json.Unmarshal(params, &e)
		e.Event = event
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })

	res, err := n.terminalWatch(ctx, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res["cols"] != 80 || res["rows"] != 24 {
		t.Fatalf("watch = %v", res)
	}
	// The fake's stream ends after three frames: the node observes again, a new epoch from a whole frame.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		k := len(got)
		mu.Unlock()
		if k >= 4 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	n.terms.Unwatch("s1")
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 4 {
		t.Fatalf("events = %+v", got)
	}
	// The two diffs come right after the whole frame and go out as one, "d1" + "d2".
	a, b := got[0], got[2]
	if a.Event != "terminal.frame" || !a.Full || a.Seq != 1 || a.Cols != 80 || a.Data != "RlVMTA==" ||
		got[1].Seq != 2 || got[1].Full || got[1].Data != base64.StdEncoding.EncodeToString([]byte("d1d2")) {
		t.Fatalf("first stream = %+v", got[:2])
	}
	if !b.Full || b.Seq != 1 || b.Epoch == a.Epoch {
		t.Fatalf("second stream = %+v (first epoch %s)", b, a.Epoch)
	}
}

func TestTerminalWatchNeedsARunningSession(t *testing.T) {
	n := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{}, nil), state: newState(),
		hosts: herdrHosts(&herdr.Client{Bin: fakeObserveHerdr(t)})}
	if _, err := n.terminalWatch(context.Background(), "gone", nil); err == nil {
		t.Fatal("watched a session that is not running")
	}
}

// fakeControlHerdr is herdr's terminal session control: a whole frame at the size asked for, then what comes in on
// stdin goes to log (a resize answers with a whole frame, "TAKE" plays someone taking the slot), and stdin closing is
// the release. With busy present, a control without --takeover finds the slot held.
func fakeControlHerdr(t *testing.T) (bin, log, busy string) {
	t.Helper()
	dir := t.TempDir()
	bin, log, busy = filepath.Join(dir, "herdr"), filepath.Join(dir, "log"), filepath.Join(dir, "busy")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
"terminal session")
  [ "$4" = "--help" ] && exit 0
  case "$*" in *--takeover*) ;; *) if [ -f %[2]q ]; then
    echo '{"type":"terminal.closed","reason":"terminal attach failed: terminal t1 already has an attached client; retry with --takeover"}'; exit 0; fi ;; esac
  echo "start $*" >> %[1]q
  echo '{"type":"terminal.frame","seq":1,"full":true,"width":44,"height":30,"encoding":"ansi","bytes":"RlVMTA=="}'
  while read -r line; do
    printf "%%s\n" "$line" >> %[1]q
    case "$line" in
    *terminal.resize*) echo '{"type":"terminal.frame","seq":2,"full":true,"width":40,"height":20,"encoding":"ansi","bytes":"RlVMTA=="}' ;;
    *TAKE*) echo '{"type":"terminal.closed","reason":"terminal attach taken over"}'; exit 0 ;;
    esac
  done
  echo released >> %[1]q
  echo '{"type":"terminal.closed","reason":"detached"}' ;;
*) exit 1 ;;
esac
`, log, busy)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log, busy
}

// controlNode is a node on a fake herdr, wired to a hub peer whose events are collected.
func controlNode(t *testing.T, bin string) (*Node, *rpc.Peer, func() []termEvent) {
	t.Helper()
	classic.ControlSupport.Set(bin, true)
	n := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, nil), state: newState(),
		hosts: herdrHosts(&herdr.Client{Bin: bin})}
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	n.peer.OnEvent = n.onTerminalEvent
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var got []termEvent
	hub.OnEvent = func(event string, params json.RawMessage) {
		var e termEvent
		_ = json.Unmarshal(params, &e)
		e.Event = event
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() {
		if s := n.terms.Of("s1"); s != nil {
			if c := s.Driver(); c != nil {
				n.terms.Unwatch("s1")
				select { // the fake writes its log until it goes
				case <-c.Done():
				case <-time.After(5 * time.Second):
				}
			}
		}
		cancel()
		_ = n2hW.Close()
		_ = h2nW.Close()
	})
	return n, hub, func() []termEvent { mu.Lock(); defer mu.Unlock(); return append([]termEvent(nil), got...) }
}

func readLog(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestTerminalControlTypesResizesAndLetsGo(t *testing.T) {
	bin, log, _ := fakeControlHerdr(t)
	n, hub, events := controlNode(t, bin)
	res, err := n.terminalWatch(context.Background(), "s1", &termControl{Cols: 44, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	if res["control"] != true || res["cols"] != 44 || res["rows"] != 30 {
		t.Fatalf("watch = %v", res)
	}
	if l := readLog(log); !strings.Contains(l, "control w1:p1 --cols 44 --rows 30") || strings.Contains(l, "--takeover") {
		t.Fatalf("herdr ran %q", l)
	}
	_ = hub.Notify("terminal.input", map[string]any{"session_id": "s1", "text": "ab\r"})
	_ = hub.Notify("terminal.resize", map[string]any{"session_id": "s1", "cols": 40, "rows": 20})
	_ = hub.Notify("terminal.scroll", map[string]any{"session_id": "s1", "lines": 3, "up": true})                         // an old hub: no cell
	_ = hub.Notify("terminal.scroll", map[string]any{"session_id": "s1", "lines": 2, "up": false, "column": 7, "row": 9}) // under the finger
	_ = hub.Notify("terminal.click", map[string]any{"session_id": "s1", "column": 5, "row": 7})
	_ = hub.Notify("terminal.mouse", map[string]any{"session_id": "s1", "action": "drag", "button": "right", "column": 6, "row": 8, "modifiers": 5})
	_ = hub.Notify("terminal.mouse", map[string]any{"session_id": "s1", "action": "bogus", "button": "left", "column": 6, "row": 8}) // herdr would not parse it: not sent
	waitFor(t, "the resized frame", func() bool {
		for _, e := range events() {
			if e.Event == "terminal.frame" && e.Full && e.Cols == 40 {
				return true
			}
		}
		return false
	})
	waitFor(t, "the mouse events", func() bool { return strings.Contains(readLog(log), `"modifiers":5`) })
	l := readLog(log)
	// One wheel event a line (herdr gives a program one per command, whatever "lines" says), over a cell of the
	// screen: the middle when the hub did not say (at 1;1 Codex's pinned prompt takes it and nothing scrolls).
	if !strings.Contains(l, `{"text":"ab\r","type":"terminal.input"}`) || !strings.Contains(l, `{"cols":40,"rows":20,"type":"terminal.resize"}`) ||
		strings.Count(l, `{"column":20,"direction":"up","lines":1,"row":10,"type":"terminal.scroll"}`) != 3 ||
		strings.Count(l, `{"column":7,"direction":"down","lines":1,"row":9,"type":"terminal.scroll"}`) != 2 ||
		!strings.Contains(l, `{"action":"down","button":"left","column":5,"row":7,"type":"terminal.mouse"}`) ||
		!strings.Contains(l, `{"action":"up","button":"left","column":5,"row":7,"type":"terminal.mouse"}`) ||
		!strings.Contains(l, `{"action":"drag","button":"right","column":6,"modifiers":5,"row":8,"type":"terminal.mouse"}`) ||
		strings.Contains(l, "bogus") {
		t.Fatalf("herdr got %q", l)
	}
	n.terms.Unwatch("s1")
	waitFor(t, "the release", func() bool { return strings.Contains(readLog(log), "released") })
	for _, e := range events() {
		if e.Event == "terminal.end" {
			t.Fatalf("letting go on the hub's word is not an end to report: %+v", e)
		}
	}
}

func TestTerminalControlAsksBeforeTakingOver(t *testing.T) {
	bin, log, busy := fakeControlHerdr(t)
	if err := os.WriteFile(busy, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	n, _, _ := controlNode(t, bin)
	_, err := n.terminalWatch(context.Background(), "s1", &termControl{Cols: 44, Rows: 30})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "attach_busy" {
		t.Fatalf("busy slot: %v", err)
	}
	if _, err := n.terminalWatch(context.Background(), "s1", &termControl{Cols: 44, Rows: 30, Takeover: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readLog(log), "--takeover") {
		t.Fatal("did not take over")
	}
}

func TestTerminalControlEndsWhenTakenOrForgotten(t *testing.T) {
	bin, log, _ := fakeControlHerdr(t)
	n, hub, events := controlNode(t, bin)
	if _, err := n.terminalWatch(context.Background(), "s1", &termControl{Cols: 44, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	_ = hub.Notify("terminal.input", map[string]any{"session_id": "s1", "text": "TAKE"})
	ended := func() *termEvent {
		for _, e := range events() {
			if e.Event == "terminal.end" {
				return &e
			}
		}
		return nil
	}
	waitFor(t, "terminal.end", func() bool { return ended() != nil })
	if e := ended(); !e.Taken || !e.Control {
		t.Fatalf("end = %+v", e)
	}

	old := termLease
	termLease = 100 * time.Millisecond
	t.Cleanup(func() { termLease = old })
	n2, _, events2 := controlNode(t, bin)
	if _, err := n2.terminalWatch(context.Background(), "s1", &termControl{Cols: 44, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the lease to run out", func() bool {
		for _, e := range events2() {
			if e.Event == "terminal.end" && e.Control && !e.Taken {
				return true
			}
		}
		return false
	})
	// The node reports the end as it closes stdin; the fake herdr is still writing its log in the test's directory
	// until it has said so (the directory cannot be removed under it).
	waitFor(t, "the fake herdr to let go", func() bool { return strings.Contains(readLog(log), "released") })
}
