package node

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal remote helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// threadCalls is how many thread/* requests the fake app-server got.
func (f *remoteFixture) threadCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := 0
	for _, m := range f.got {
		if strings.HasPrefix(m.Method, "thread/") {
			calls++
		}
	}
	return calls
}

// conns is how many connections the fake app-server is serving now, and how many it accepted in all.
func (f *remoteFixture) conns() (open, accepted int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open, f.accepted
}

const remoteRaw = "11111111-2222-3333-4444-555555555555"

const remoteOther = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

type remoteFixture struct {
	mu            sync.Mutex
	home          string
	threads       []string
	got           []codexMessage
	socket        *websocket.Conn
	replies       []codexMessage
	drop          string
	reject        string
	rejectCode    int    // the error code a rejected call gets; 0: -32600
	rejectMessage string // the error text a rejected call gets; empty: "rejected"
	hangup        string // a call to it closes the connection instead of an answer
	// slowRead: threads whose thread/read is never answered, as an app-server too slow for it.
	slowRead      map[string]bool
	resumeRequest bool
	ephemeral     string
	// active: thread/read and thread/resume say a turn runs in the threads (status "active"), as while one does.
	active bool
	// models answers model/list; threadModel / threadEffort are the threads' configured model and effort (codex_effort.go).
	models                    any
	threadModel, threadEffort string
	// archive plays thread/archive and thread/unarchive on the home's files (archive_test.go), before any reject.
	archive func(method, thread string)
	// backgroundReply overrides the versioned inventory fixture's terminal response.
	backgroundReply map[string]any
	backgroundPages map[string]map[string]any
	response        func(string, map[string]any) (any, bool)
	// open: the connections being served now; accepted: every connection served so far. A connection stops counting
	// as open only once all it carried is in got.
	open, accepted int
}

func (f *remoteFixture) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	f.mu.Lock()
	f.socket = c
	f.open++
	f.accepted++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.open--
		f.mu.Unlock()
	}()
	for {
		_, b, err := c.Read(r.Context())
		if err != nil {
			return
		}
		var m codexMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		f.mu.Lock()
		f.got = append(f.got, m)
		ids := append([]string(nil), f.threads...)
		drop, reject, code, rejectMessage, ephemeral, hangup := f.drop, f.reject, f.rejectCode, f.rejectMessage, f.ephemeral, f.hangup
		models, model, effort, archive := f.models, f.threadModel, f.threadEffort, f.archive
		background := f.backgroundReply
		backgroundPages := f.backgroundPages
		status := map[string]any{"type": "idle"}
		if f.active {
			status = map[string]any{"type": "active", "activeFlags": []string{}}
		}
		response := f.response
		f.mu.Unlock()
		if code == 0 {
			code = -32600
		}
		if m.Method == "" {
			f.mu.Lock()
			f.replies = append(f.replies, m)
			f.mu.Unlock()
			continue
		}
		if len(m.ID) == 0 {
			continue
		}
		if m.Method == drop {
			continue
		}
		if m.Method == hangup {
			return
		}
		if archive != nil && (m.Method == "thread/archive" || m.Method == "thread/unarchive") {
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			archive(m.Method, p.ThreadID)
		}
		if m.Method == reject {
			if rejectMessage == "" {
				rejectMessage = "rejected"
			}
			f.push(map[string]any{"id": m.ID, "error": map[string]any{"code": code, "message": rejectMessage}})
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(m.Params, &p)
		var result any = map[string]any{}
		thread, _ := p["threadId"].(string)
		d := map[string]any{"id": thread, "name": "合成会话", "cwd": f.home, "status": status}
		if model != "" {
			d["model"] = model
		}
		if effort != "" {
			d["reasoningEffort"] = effort
		}
		if response != nil {
			if value, handled := response(m.Method, p); handled {
				if rpcErr, ok := value.(*codexError); ok {
					f.push(map[string]any{"id": m.ID, "error": rpcErr})
				} else {
					f.push(map[string]any{"id": m.ID, "result": value})
				}
				continue
			}
		}
		switch m.Method {
		case "thread/queue/add":
			f.push(map[string]any{"id": m.ID, "error": &codexError{Code: -32601, Message: "method not found"}})
			continue
		case "initialize":
			result = map[string]any{"codexHome": f.home}
		case "thread/loaded/list":
			if p["cursor"] == nil && len(ids) > 1 {
				result = map[string]any{"data": ids[:1], "nextCursor": "page2"}
			} else {
				if len(ids) > 1 {
					ids = ids[1:]
				}
				result = map[string]any{"data": ids}
			}
		case "thread/read":
			f.mu.Lock()
			slow := f.slowRead[thread]
			f.mu.Unlock()
			if slow {
				continue
			}
			if thread == ephemeral {
				// What Codex 0.166's TUI leaves loaded after naming a thread.
				d = map[string]any{"id": thread, "ephemeral": true, "path": nil, "threadSource": "thread_title", "cwd": f.home, "status": map[string]any{"type": "active", "activeFlags": []string{}}}
			}
			result = map[string]any{"thread": d}
		case "thread/backgroundTerminals/list":
			result = map[string]any{"data": []any{}}
			if background != nil {
				result = background
			}
			if backgroundPages != nil {
				cursor, _ := p["cursor"].(string)
				result = backgroundPages[cursor]
			}
		case "thread/resume":
			result = map[string]any{"thread": d}
		case "turn/start":
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			fallthrough // its effort is the thread's from then on, as a settings update's
		case "thread/settings/update":
			f.mu.Lock()
			if mod, ok := p["model"].(string); ok {
				f.threadModel = mod
			}
			if e, ok := p["effort"].(string); ok {
				f.threadEffort = e
			}
			f.mu.Unlock()
		case "model/list":
			if models != nil {
				result = models
			}
		}
		f.push(map[string]any{"id": m.ID, "result": result})
		f.mu.Lock()
		request := f.resumeRequest
		f.mu.Unlock()
		if m.Method == "thread/resume" && request {
			f.push(map[string]any{"id": 71, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": thread, "itemId": "cmd-1", "command": "printf synthetic"}})
		}
	}
}

func (f *remoteFixture) push(v any) {
	f.mu.Lock()
	socket := f.socket
	f.mu.Unlock()
	if socket == nil {
		return
	}
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = socket.Write(ctx, websocket.MessageText, b)
}

func (f *remoteFixture) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.got {
		if m.Method == method {
			n++
		}
	}
	return n
}

func (f *remoteFixture) replyCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.replies) }

func remoteTestNode(t *testing.T) *Node {
	n, home := testNode(t)
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return n.codices.scan(), true }
	fixtureCodexIndex(n.codices)
	n.logger = log.New(io.Discard, "", 0)
	n.metas = map[string]quickMeta{}
	n.bgScans = map[string]*bgScan{}
	n.dir = filepath.Join(home, ".persona")
	n.configureCodex(proto.CodexConfig{})
	return n
}

func connectRemoteFixture(t *testing.T, n *Node, home, id string, threads ...string) (*remoteFixture, *codexRemote) {
	t.Helper()
	f := &remoteFixture{home: home, threads: threads}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	c := connectFixtureEndpoint(t, n, home, id, "ws"+strings.TrimPrefix(server.URL, "http"))
	return f, c
}

func (f *remoteFixture) readCount(thread string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.got {
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if m.Method == "thread/read" && json.Unmarshal(m.Params, &p) == nil && p.ThreadID == thread {
			n++
		}
	}
	return n
}

// readCounts is how many thread/read calls each thread has had, counted in one pass.
func (f *remoteFixture) readCounts() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := map[string]int{}
	for _, m := range f.got {
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if m.Method == "thread/read" && json.Unmarshal(m.Params, &p) == nil {
			counts[p.ThreadID]++
		}
	}
	return counts
}

func remoteAssistantTestNode(t *testing.T) *Node {
	t.Helper()
	n := remoteTestNode(t)
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	return n
}

func writeOfflineAssistantHeader(t *testing.T, base, raw, cwd string, data map[string]any) string {
	t.Helper()
	now := time.Now()
	writeRollout(t, base, raw, cwd, now, now)
	path := rolloutPath(filepath.Join(base, ".codex"), raw)
	writeOfflineAssistantHeaderAt(t, path, raw, cwd, data)
	return path
}

func writeOfflineAssistantHeaderAt(t *testing.T, path, raw, cwd string, data map[string]any) {
	t.Helper()
	payload := map[string]any{"id": raw, "cwd": cwd, "originator": codexAssistantClient}
	for key, value := range data {
		payload[key] = value
	}
	header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(header, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// daemonPane is a node with a live Codex pane whose thread (remoteRaw) a connected app-server runs.
func daemonPane(t *testing.T) (*Node, *remoteFixture, *codexRemote, *fakeHub) {
	t.Helper()
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	home := canonicalCodexHome(filepath.Join(n.home, ".codex"), n.home) // the default home: thread ids stay as they are
	f, c := connectRemoteFixture(t, n, home, "daemon", remoteRaw)
	if id := n.registerCodex(home, remoteRaw, ""); id != remoteRaw {
		t.Fatalf("registered as %q", id)
	}
	n.mu.Lock()
	n.agents[remoteRaw] = host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: home, AgentStatus: proto.StatusIdle}
	n.mu.Unlock()
	return n, f, c, fh
}

func (f *remoteFixture) sent(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, m := range f.got {
		if m.Method == method {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			out = append(out, p)
		}
	}
	return out
}
