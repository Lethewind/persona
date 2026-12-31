package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// carryTranscript is a transcript of about 8 KiB (twice bgHeadLen) whose background command started at; tag makes its
// first line differ from another one's of the same length.
func carryTranscript(at time.Time, tag byte) []byte {
	ts := at.UTC().Format(time.RFC3339)
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"type":"user","uuid":"u0","timestamp":%q,"cwd":"/work/carry","message":{"role":"user","content":"start %c"}}`+"\n", ts, tag)
	fmt.Fprintf(&b, `{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 600","run_in_background":true}}]}}`+"\n", ts)
	fmt.Fprintf(&b, `{"type":"user","uuid":"u1","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command running in background with ID: b1. Output is being written to: /tmp/tasks/b1.output"}]}}`+"\n", ts)
	for i := 0; b.Len() < 2*bgHeadLen; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"p%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"waiting %d"}]}}`+"\n", i, ts, i)
	}
	return b.Bytes()
}

// A scan carried to the next connection's Node resumes only while the path holds the same file and head bytes.
func TestCarriedScanRevalidated(t *testing.T) {
	now := time.Now()
	src := carryTranscript(now, 'a')
	background := `{"type":"assistant","uuid":"a2","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"sleep 700","run_in_background":true}}]}}` + "\n" +
		`{"type":"user","uuid":"u2","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu2","content":"Command running in background with ID: b2. Output is being written to: /tmp/tasks/b2.output"}]}}` + "\n"
	more := fmt.Sprintf(background, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	replace := func(t *testing.T, path string, b []byte) { // another file (inode) at the path
		t.Helper()
		writeFile(t, path+".new", string(b))
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, path string)
		kept   bool
	}{
		{"appended", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(more); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"renamed, another file at the path", func(t *testing.T, path string) {
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, string(append(carryTranscript(now, 'b'), more...)))
		}, false},
		{"truncated", func(t *testing.T, path string) {
			if err := os.Truncate(path, int64(len(src)/2)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"rewritten in place, same size", func(t *testing.T, path string) { writeFile(t, path, string(carryTranscript(now, 'b'))) }, false},
		{"same bytes, another inode", func(t *testing.T, path string) { replace(t, path, append(bytes.Clone(src), more...)) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeFile(t, path, string(src))
			n1, n2, carry := &Node{}, &Node{}, &transcriptindex.Carry[quickMeta, *bgScan]{}
			if tasks, _, _, _ := n1.backgroundTasks(path); len(tasks) != 1 {
				t.Fatalf("first connection: %d background tasks, want 1", len(tasks))
			}
			n1.handOverBgScans(carry)
			c.change(t, path)
			n2.adoptBgScans(carry)
			sc := n2.transcriptMetaCache.Scans().Value(path)
			if sc == nil || sc.off != int64(len(src)) {
				t.Fatal("the scan was not carried")
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			sc.mu.Lock()
			sc.checkCarried(f, st)
			kept := sc.off == int64(len(src))
			sc.mu.Unlock()
			f.Close()
			if kept != c.kept {
				t.Fatalf("kept the carried offset: %v, want %v", kept, c.kept)
			}
			got, _, _, _ := n2.backgroundTasks(path)
			want, _, _, _ := (&Node{}).backgroundTasks(path)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("background tasks after the change\n got %+v\nwant %+v", got, want)
			}
		})
	}
	t.Run("deleted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeFile(t, path, string(src))
		n1, n2, carry := &Node{}, &Node{}, &transcriptindex.Carry[quickMeta, *bgScan]{}
		n1.meta(path, mustStat(t, path))
		n1.handOverBgScans(carry)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		n2.adoptBgScans(carry)
		n2.pruneGoneMetas(nil)
		if n2.transcriptMetaCache.Scans().Len() != 0 || n2.transcriptMetaCache.Metas().Len() != 0 {
			t.Fatalf("deleted carried entries stay: scans=%d metas=%d", n2.transcriptMetaCache.Scans().Len(), n2.transcriptMetaCache.Metas().Len())
		}
	})
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Carried quick metas are reused on reconnect when size+mtime match, and zeroed readAt forces a re-read on change.
func TestCarriedQuickMetaReuseAndInvalidation(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "s.jsonl"), time.Now().Truncate(time.Second)
	writeFile(t, path, string(carryTranscript(now, 'a')))
	st := mustStat(t, path)
	n1, n2, carry := &Node{}, &Node{}, &transcriptindex.Carry[quickMeta, *bgScan]{}
	if m1 := n1.metaQuick(path, st); m1.cwd != "/work/carry" || m1.readAt.IsZero() {
		t.Fatalf("unexpected initial quickMeta: cwd=%q readAt=%v", m1.cwd, m1.readAt)
	}
	n1.handOverBgScans(carry)
	n2.adoptBgScans(carry)
	if adopted, ok := n2.transcriptMetaCache.Metas().Get(path); !ok || !adopted.readAt.IsZero() {
		t.Fatalf("carried quickMeta must be present with zero readAt: ok=%v readAt=%v", ok, adopted.readAt)
	}
	if m2 := n2.metaQuick(path, st); m2.cwd != "/work/carry" || !m2.readAt.IsZero() {
		t.Fatalf("unchanged file was re-read instead of reusing carried quickMeta: cwd=%q readAt=%v", m2.cwd, m2.readAt)
	}
	appended := fmt.Sprintf(`{"type":"assistant","uuid":"a9","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"after reconnect"}]}}`+"\n", now.Add(time.Second).UTC().Format(time.RFC3339))
	writeFile(t, path, string(carryTranscript(now, 'a'))+appended)
	st2 := mustStat(t, path)
	if m3 := n2.metaQuick(path, st2); m3.lastText != "after reconnect" || m3.size != st2.Size() || m3.readAt.IsZero() {
		t.Fatalf("changed file reused stale carried quickMeta: lastText=%q size=%d/%d readAt=%v", m3.lastText, m3.size, st2.Size(), m3.readAt)
	}
}

// A resident node's next connection carries background scans and quick metas across reconnects.
func TestAttachCarriesBackgroundScans(t *testing.T) {
	home := shortHome(t)
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_CONFIG_DIR", "HERDR_CONFIG_PATH", "XDG_CONFIG_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PATH", os.Getenv("PATH"))
	defer func(v int64) { bgSyncLimit = v }(bgSyncLimit)
	bgSyncLimit = 1 << 10
	const id = "c0ffee00-0000-4000-8000-000000000001"
	path := filepath.Join(home, ".claude", "projects", "-work-carry", id+".jsonl")
	writeFile(t, path, string(carryTranscript(time.Now(), 'a')))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var nodes []*Node
	extra, done := make(chan net.Conn), make(chan error, 1)
	go func() {
		done <- attachTestResident(ctx, func() (*Node, error) {
			n, err := New("test")
			if err == nil {
				testSetScan(n, func() map[int]claude.ProcEnv { return nil })
				n.codices.scan = func() []codexProcess { return nil }
				n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
				mu.Lock()
				nodes = append(nodes, n)
				mu.Unlock()
			}
			return n, err
		}, extra, nil)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Attach: %v", err)
		}
	}()
	connect := func() (*rpc.Peer, net.Conn) {
		a, b := net.Pipe()
		hub := rpc.New("h", a)
		hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		go func() { _ = hub.Serve(ctx, a) }()
		extra <- b
		if err := hub.Call(ctx, "node.configure", map[string]any{"machine_id": "m1", "herdr_autostart": false, "botmux": false}, nil); err != nil {
			t.Fatal(err)
		}
		return hub, a
	}
	nodeOf := func(i int) *Node {
		mu.Lock()
		defer mu.Unlock()
		return nodes[i]
	}
	listed := func(hub *rpc.Peer, i int, readMeta bool) bool {
		t.Helper()
		offlineCache.Lock()
		offlineCache.at = time.Time{}
		offlineCache.Unlock()
		if i == 1 {
			nodeOf(0).appendOffline(nil, nil)
		}
		var reply struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := hub.Call(ctx, "sessions.list", map[string]any{}, &reply); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(reply.Sessions, func(s proto.Session) bool { return s.SessionID == id }) {
			t.Fatalf("%s is not listed", id)
		}
		n := nodeOf(i)
		m := n.transcriptMetaCache.Metas().Value(path)
		if readMeta {
			m = n.meta(path, mustStat(t, path))
		}
		return !m.bgWait && len(m.bg) == 1 && strings.Contains(m.bg[0].Command, "sleep 600")
	}
	scanOf := func(i int) *bgScan { return nodeOf(i).transcriptMetaCache.Scans().Value(path) }
	hub, conn := connect()
	if listed(hub, 0, false) {
		t.Fatal("first connection: the first list has the task before any read of the transcript")
	}
	waitFor(t, "the first connection's read of the transcript", func() bool { return listed(hub, 0, true) })
	first := scanOf(0)
	conn.Close()
	hub, conn = connect()
	defer conn.Close()
	if !listed(hub, 1, true) || scanOf(1) != first {
		t.Fatal("second connection: missing carried background task or scan")
	}
}

// Concurrent reconnects handing carry maps across one resident bundle must stay race-free.
func TestCarryConcurrentReconnects(t *testing.T) {
	c := &connectionCarry{bg: &transcriptindex.Carry[quickMeta, *bgScan]{}, finished: &finishedCarry{}}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				old := &Node{finishedSince: map[string]finishedClock{"p": {since: time.Now()}}, blockedAt: map[string]time.Time{"b": time.Now()}, agentTerms: map[string]string{"t": "s"}}
				old.transcriptMetaCache.Metas().Put("s.jsonl", quickMeta{size: 42, readAt: time.Now()})
				c.handOver(old)
				next := &Node{state: newRecords()}
				c.adopt(next)
			}
		}()
	}
	wg.Wait()
}
