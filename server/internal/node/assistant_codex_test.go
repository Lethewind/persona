package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// fakeAppServer plays `codex app-server` on the other end of a nodeassistant.CodexConn: it records what the node sends, answers
// requests with canned results, and pushes notifications / requests of its own. The frames follow what codex-cli
// 0.159.3 sent in a real run (docs/assistant/assistant.md "Codex").
type fakeAppServer struct {
	t   *testing.T
	out io.Writer

	mu          sync.Mutex
	got         []agentexec.CodexMessage // requests and notifications from the node
	replies     map[string]agentexec.CodexMessage
	waiting     map[string]chan agentexec.CodexMessage
	ended       chan struct{}
	results     map[string]any    // method → result
	errors      map[string]string // method → error message, instead of a result
	onCall      func(method string, params json.RawMessage) (any, *nodekit.CodexError, bool)
	beforeReply func(agentexec.CodexMessage) bool
}

func (f *fakeAppServer) serve(r io.Reader) {
	defer close(f.ended)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		var m agentexec.CodexMessage
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		f.mu.Lock()
		if m.Method == "" { // the node answering one of our requests
			f.replies[string(m.ID)] = m
			if waiting := f.waiting[string(m.ID)]; waiting != nil {
				select {
				case waiting <- m:
				default: // a duplicate response cannot hold the fixture's reader
				}
			}
			f.mu.Unlock()
			continue
		}
		f.got = append(f.got, m)
		onCall := f.onCall
		res, ok := f.results[m.Method]
		fail, failing := f.errors[m.Method]
		beforeReply := f.beforeReply
		f.mu.Unlock()
		if len(m.ID) != 0 && beforeReply != nil && !beforeReply(m) {
			continue
		}
		if len(m.ID) > 0 && onCall != nil {
			if customRes, customErr, handled := onCall(m.Method, json.RawMessage(m.Params)); handled {
				if customErr != nil {
					f.push(map[string]any{"id": m.ID, "error": map[string]any{"code": customErr.Code, "message": customErr.Message}})
				} else {
					if customRes == nil {
						customRes = map[string]any{}
					}
					f.push(map[string]any{"id": m.ID, "result": customRes})
				}
				continue
			}
		}
		if len(m.ID) > 0 && failing {
			f.push(map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": fail}})
			continue
		}
		if len(m.ID) > 0 {
			if !ok {
				res = map[string]any{}
			}
			f.push(map[string]any{"id": m.ID, "result": res})
		}
	}
}

// beforeAnswer runs do on every request before its answer goes out.
func (f *fakeAppServer) beforeAnswer(do func(agentexec.CodexMessage)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeReply = func(m agentexec.CodexMessage) bool { do(m); return true }
}

func (f *fakeAppServer) push(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = f.out.Write(append(b, '\n'))
	return err
}

func (f *fakeAppServer) sent(method string) []agentexec.CodexMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []agentexec.CodexMessage
	for _, m := range f.got {
		if m.Method == method {
			out = append(out, m)
		}
	}
	return out
}

// request sends a request to the node and waits for its answer.
func (f *fakeAppServer) request(id int, method string, params any) map[string]any {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := f.requestReply(ctx, id, method, params)
	if err != nil {
		f.t.Fatalf("%s not answered: %v", method, err)
	}
	var res map[string]any
	_ = json.Unmarshal(r.Result, &res)
	return res
}

// requestReply observes the actual response, including an error, without a polling
// timer. Register before writing so a response that arrives at once cannot be lost.
func (f *fakeAppServer) requestReply(ctx context.Context, id int, method string, params any) (agentexec.CodexMessage, error) {
	if err := ctx.Err(); err != nil {
		return agentexec.CodexMessage{}, err
	}
	key, _ := json.Marshal(id)
	waiting := make(chan agentexec.CodexMessage, 1)
	f.mu.Lock()
	if f.waiting[string(key)] != nil {
		f.mu.Unlock()
		return agentexec.CodexMessage{}, fmt.Errorf("fixture request %d is already waiting", id)
	}
	f.waiting[string(key)] = waiting
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.waiting, string(key))
		f.mu.Unlock()
	}()
	if err := f.push(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return agentexec.CodexMessage{}, err
	}
	select {
	case reply := <-waiting:
		return reply, nil
	case <-ctx.Done():
		return agentexec.CodexMessage{}, ctx.Err()
	case <-f.ended:
		select { // the final response is still usable when EOF immediately follows it
		case reply := <-waiting:
			return reply, nil
		default:
			return agentexec.CodexMessage{}, io.EOF
		}
	}
}

func newFakeCodex(t *testing.T, n *Node, cwd string, started ...func(*procNow)) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	return newFakeCodexOn(t, n, cwd, agentexec.CodexLink{}, started...)
}

// listModels has c's app-server list models with the efforts each takes, and c read them.
func listModels(t *testing.T, n *Node, c *nodeassistant.CodexConn, f *fakeAppServer, models map[string][]string) {
	t.Helper()
	data := []any{}
	for name, levels := range models {
		efforts := make([]map[string]string, len(levels))
		for i, level := range levels {
			efforts[i] = map[string]string{"reasoningEffort": level}
		}
		data = append(data, map[string]any{"id": name, "model": name, "supportedReasoningEfforts": efforts})
	}
	f.mu.Lock()
	f.results["model/list"] = map[string]any{"data": data}
	f.mu.Unlock()
	n.loadCodexModels(t.Context(), c)
}

// startedToRun has a fake Codex start for execution, with no OS process behind its pipes.
func startedToRun(n *Node, execution modelExecution) func(*procNow) {
	return func(v *procNow) {
		v.Cmd, v.Model, v.Fingerprint = &exec.Cmd{}, execution, n.executionFingerprint(v.Launcher, execution)
	}
}

// newFakeCodexOn is newFakeCodex with a connection that begins from link, its key aside.
func newFakeCodexOn(t *testing.T, n *Node, cwd string, link agentexec.CodexLink, started ...func(*procNow)) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	return newFakeCodexNaming(t, n, cwd, link, nil, started...)
}

// newFakeCodexNaming is newFakeCodexOn for a conversation whose thread will tell nameGates its id.
func newFakeCodexNaming(t *testing.T, n *Node, cwd string, link agentexec.CodexLink, nameGates func(string), started ...func(*procNow)) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	inR, inW := io.Pipe()   // node → app-server
	outR, outW := io.Pipe() // app-server → node
	p := procNow{ProcessStart: agentexec.ProcessStart{Agent: "codex", Launcher: "cx_test", Cwd: cwd, Stdin: &frameSink{WriteCloser: inW}, Born: time.Now(), LastActive: time.Now()}}.proc(started...)
	n.seat().Connects(p)
	link.Key = "proc-test"
	c := nodeassistant.NewCodexConn(p, link, nameGates)
	f := &fakeAppServer{t: t, out: outW, replies: map[string]agentexec.CodexMessage{}, results: map[string]any{"mcpServerStatus/list": json.RawMessage(`{"data":[{"name":"persona","tools":{"kb_search":1,"kb_get":1,"decisions_query":1}}]}`)},
		waiting: map[string]chan agentexec.CodexMessage{}, ended: make(chan struct{})}
	go f.serve(inR)
	go n.readAssistant(p, outR)
	t.Cleanup(func() { _ = inW.Close(); _ = outW.Close(); <-f.ended })
	return p, c, f
}

func TestAssistantCodexLiveChecklist(t *testing.T) {
	n := codexTestNode(t)
	p, conn, _ := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true})

	notify := func(thread, plan string) {
		n.codexNotified(conn, "turn/plan/updated", json.RawMessage(fmt.Sprintf(`{"threadId":%q,"turnId":"turn-1","plan":%s}`, thread, plan)))
	}
	row := func() proto.Session {
		t.Helper()
		for _, session := range n.assistantSessionsIn(nil) {
			if session.SessionID == testThread {
				return session
			}
		}
		t.Fatal("headless Codex session missing from snapshot")
		return proto.Session{}
	}
	notify(testThread, `[{"step":"Inspect parser","status":"completed"},{"step":"Run tests","status":"inProgress"}]`)
	notify("other-thread", `[]`)
	if plan := row().Plan; plan == nil || plan.Done != 1 || plan.Total != 2 || plan.Current != "Run tests" {
		t.Fatalf("headless live checklist = %+v", plan)
	}
	notify(testThread, `[]`)
	if plan := row().Plan; plan != nil {
		t.Fatalf("headless clear left a checklist: %+v", plan)
	}
}

func TestCodexInterruptReportsBackgroundCleanupFailure(t *testing.T) {
	n := assistantNode(t)
	p, conn, server := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: "conv-1"}, func(v *procNow) { v.Tasks, v.TasksObserved = []string{"watch a build"}, true })
	const method = "thread/backgroundTerminals/clean"
	server.mu.Lock()
	server.errors = map[string]string{method: "terminal cleanup failed"}
	server.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := conn.Interrupt(ctx); err == nil || !strings.Contains(err.Error(), "terminal cleanup failed") {
		t.Fatalf("interrupt returned %v after failed cleanup", err)
	}
	tasks, observed := slices.Clone(nowOf(p).Tasks), nowOf(p).TasksObserved
	if !slices.Equal(tasks, []string{"watch a build"}) || observed {
		t.Fatalf("failed cleanup changed tasks to %v (observed=%t)", tasks, observed)
	}

	server.mu.Lock()
	delete(server.errors, method)
	server.mu.Unlock()
	if err := conn.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(nowOf(p).Tasks, []string{"watch a build"}) || nowOf(p).TasksObserved {
		t.Fatalf("cleanup ACK changed tasks to %v (observed=%t)", nowOf(p).Tasks, nowOf(p).TasksObserved)
	}
}

func TestCodexAssistantInterruptClearsPersistedTasks(t *testing.T) {
	for _, turn := range []string{"active", "idle", "no thread"} {
		t.Run(turn, func(t *testing.T) {
			n := assistantNode(t)
			link := map[string]agentexec.CodexLink{"active": {Thread: testThread, Turn: "turn-1"}, "idle": {Thread: testThread}}[turn]
			p, conn, server, hub := installCodexTaskFixtureOn(t, n, link, func(v *procNow) {
				v.Busy, v.TasksObserved = turn == "active", turn != "no thread"
			})
			if turn == "no thread" {
				if err := conn.CleanBackgroundTerminals(t.Context()); err != nil {
					t.Fatal(err)
				}
				if tasks, _, err := p.ObservedTasks(); err == nil || len(tasks) != 0 {
					t.Fatalf("clean without a thread claimed an inventory: %v, %v", tasks, err)
				}
				if len(hub[p.ID()].Tasks) != 1 {
					t.Fatal("direct cleanup without a thread changed persisted tasks")
				}
			}
			if err := interruptAssistantEntry(n, p.ID()); err != nil {
				t.Fatal(err)
			}
			tasks, observed := nowOf(p).Tasks, nowOf(p).TasksObserved
			state, exists := recordtest.Get(n.state, p.ID())
			hubState, hubExists := hub[p.ID()]
			if !exists || !hubExists || codexTaskProcess(n, p.ID()) != p || !p.Alive() {
				t.Fatal("successful Stop lost the session or its live process")
			}
			if observed || len(tasks)+len(state.Tasks)+len(hubState.Tasks) != 0 || p.Stopped() {
				t.Fatalf("Stop: memory=%v observed=%t state=%v hub=%v stopped=%t", tasks, observed, state.Tasks, hub[p.ID()].Tasks, p.Stopped())
			}
			wantInterrupt, wantClean := 0, 1
			if turn == "active" {
				wantInterrupt = 1
			}
			if turn == "no thread" {
				wantClean = 0
			}
			if got := len(server.sent("turn/interrupt")); got != wantInterrupt {
				t.Fatalf("interrupt requests = %d, want %d", got, wantInterrupt)
			}
			if got := len(server.sent("thread/backgroundTerminals/clean")); got != wantClean {
				t.Fatalf("cleanup requests = %d, want %d", got, wantClean)
			}
		})
	}
}

func TestCodexAssistantInterruptForgetsTasksWhenProcessExitsDuringCleanup(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(p)
	done := make(chan error, 1)
	go func() { done <- interruptAssistantEntry(n, p.ID()) }()
	clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
	n.takeAssistant(p.ID())
	conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(hub[p.ID()].Tasks) != 0 {
		t.Fatalf("Stop left tasks for the exited process: %v", hub[p.ID()].Tasks)
	}
}

func TestCodexCompactionLoopRefreshesPersistedTasks(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "compaction-turn"})
	requests := captureCodexTaskRequests(p)
	interrupted := make(chan struct{})
	go func() {
		n.stopCodexLoop(conn, 95, 100, "test-model")
		close(interrupted)
	}()
	interrupt := nextCodexTaskRequest(t, requests, "turn/interrupt")
	conn.Receive(agentexec.CodexMessage{ID: interrupt.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
	conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	awaitCodexTaskSync(t, interrupted)
	assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 2)
	done := taskReader(p)
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
	awaitCodexTaskSync(t, done)
	assertCodexTaskInventory(t, n, p, hub, nil, true, 3)
}

func TestCodexCommandCompletionCoalescesAndRefreshesTasks(t *testing.T) {
	for _, lateError := range []bool{false, true} {
		name := "superseded list"
		if lateError {
			name = "superseded error"
		}
		t.Run(name, func(t *testing.T) {
			n := assistantNode(t)
			p, conn, server, hub := installCodexTaskFixture(t, n)
			requests := captureCodexTaskRequests(p)
			pushCompletion := func(id string) error {
				return server.push(map[string]any{"method": "item/completed", "params": map[string]any{
					"threadId": p.ID(), "item": map[string]any{"type": "commandExecution", "id": id},
				}})
			}
			if err := pushCompletion("first"); err != nil {
				t.Fatal(err)
			}
			first := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			before, _ := p.TasksNone()
			notified := make(chan error, 1)
			go func() { notified <- pushCompletion("last") }()
			select {
			case err := <-notified:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("an in-flight background list blocked the notification reader")
			}
			waitFor(t, "trailing inventory scheduled", func() bool {
				now, _ := p.TasksNone()
				return now != before
			})
			done := taskReader(p)
			revision, _ := p.TasksNone()
			select {
			case m := <-requests:
				t.Fatalf("overlapping inventory request: %s", m.Method)
			default:
			}

			reply := agentexec.CodexMessage{ID: first.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"old snapshot"}]}`))}
			if lateError {
				reply.Error = &nodeproto.CodexError{Code: -32000, Message: "superseded list failed"}
			}
			conn.Receive(reply)
			last := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			now, _ := p.TasksNone()
			observed, unchanged := nowOf(p).TasksObserved, now == revision && slices.Equal(nowOf(p).Tasks, []string{"watch CI"})
			if !observed || !unchanged || !slices.Equal(hub[p.ID()].Tasks, []string{"watch CI"}) {
				t.Fatalf("superseded reply changed inventory: observed=%t unchanged=%t hub=%v", observed, unchanged, hub[p.ID()].Tasks)
			}
			conn.Receive(agentexec.CodexMessage{ID: last.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			awaitCodexTaskSync(t, done)
			tasks, observed := nowOf(p).Tasks, nowOf(p).TasksObserved
			if !observed || len(tasks)+len(hub[p.ID()].Tasks) != 0 {
				t.Fatalf("trailing reply did not clear inventory: observed=%t memory=%v hub=%v", observed, tasks, hub[p.ID()].Tasks)
			}
		})
	}
}

func TestCodexTerminalCleanupSkipsCanceledRequest(t *testing.T) {
	n := assistantNode(t)
	_, conn, server := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: "conv-1"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := conn.Interrupt(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled interrupt returned %v", err)
	}
	if calls := server.sent("thread/backgroundTerminals/clean"); len(calls) != 0 {
		t.Fatalf("sent %d cleanup requests after cancellation", len(calls))
	}
}

// fakeHub answers the node's calls the way the hub would: the Feishu gate config, the snapshot, and the phone's answers.
type fakeHub struct {
	modeSets      []proto.ModeSetEvent
	events        []string // every event's name, in order
	mu            sync.Mutex
	asked         []proto.Interaction
	answer        func(proto.Interaction) proto.Resolution
	deltas        []string
	model         map[string]any    // assistant.model's answer; nil: an older hub without it
	state         any               // state.load's sessions value, in the hub's persisted representation
	queried       map[string]string // the session id the node asked about, by method
	context       map[string]any    // assistant.context's answer; nil: just a snapshot
	acks          []json.RawMessage // assistant.context calls that acked view errors
	mcp           []map[string]any  // the mcp.tools / mcp.call params relayed ("method" says which)
	catalogDigest string
	onCatalog     func()
	mcpTools      []proto.Tool          // optional tools list returned by mcp.tools; nil returns []proto.Tool{}
	onModel       func()                // called as assistant.model is asked, before it answers (model_restore_test.go)
	onContext     func(context.Context) // optional isolated snapshot delay (assistant_send_latency_test.go)
	pushed        map[string][]pushRow  // each row the node pushed (sessions.changed), by session id
	byEvent       map[string][]string   // each event's params, by its name
	// pushedSessions is the latest full row the node pushed for each session id (including Compaction), so tests
	// can assert the exact state clients receive.
	pushedSessions map[string]proto.Session
	// onApproval observes a Codex parent hint and can supply an extended resolution.
	onApproval func(proto.Interaction, string) any

	// larkErr, when set, is assistant.lark's error: a manager that cannot answer it.
	larkErr error
}

// pushRow is a row's status in one sessions.changed push, and when it came.
type pushRow struct {
	status string
	at     time.Time
}

func (h *fakeHub) setCatalog(digest string, probe func()) {
	h.mu.Lock()
	h.catalogDigest, h.onCatalog = digest, probe
	h.mu.Unlock()
}

// rows are conversation id's rows in the node's pushes so far, in order.
func (h *fakeHub) rows(id string) []pushRow {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pushRow(nil), h.pushed[id]...)
}

func (h *fakeHub) interactions() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Interaction(nil), h.asked...)
}

func withFakeHub(t *testing.T, n *Node) *fakeHub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	// The goroutine below serves this peer, not whatever n.peer holds when it runs: a test may put its own hub in
	// front afterwards (TestCodexRemoteTurnBegunBeforeJoining), and reading the field there would race that write.
	peer := rpc.New("n", n2hW)
	n.peer = peer
	hub := rpc.New("h", h2nW)
	fh := &fakeHub{answer: func(proto.Interaction) proto.Resolution { yes := true; return proto.Resolution{Allow: &yes} }, byEvent: map[string][]string{}}
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "assistant.lark":
			fh.mu.Lock()
			err := fh.larkErr
			fh.mu.Unlock()
			if err != nil {
				return nil, err
			}
			return proto.AssistantLark{}, nil
		case "state.load":
			fh.mu.Lock()
			defer fh.mu.Unlock()
			return map[string]any{"sessions": fh.state}, nil
		case "assistant.context":
			var p struct {
				Ack json.RawMessage `json:"ack"`
			}
			_ = json.Unmarshal(params, &p)
			fh.mu.Lock()
			onContext := fh.onContext
			fh.mu.Unlock()
			if len(p.Ack) == 0 && onContext != nil {
				onContext(ctx)
			}
			fh.mu.Lock()
			defer fh.mu.Unlock()
			if len(p.Ack) > 0 {
				fh.acks = append(fh.acks, p.Ack)
				return map[string]any{}, nil
			}
			if fh.context != nil {
				return fh.context, nil
			}
			return map[string]any{"text": "snapshot"}, nil
		case "assistant.model":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			fh.mu.Lock()
			onModel := fh.onModel
			fh.mu.Unlock()
			if onModel != nil {
				onModel()
			}
			fh.mu.Lock()
			defer fh.mu.Unlock()
			if fh.queried == nil {
				fh.queried = map[string]string{}
			}
			fh.queried[method] = p.SessionID
			if fh.model == nil {
				return nil, fmt.Errorf("unknown method %s", method)
			}
			return fh.model, nil
		case "mcp.tools", "mcp.call":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			p["method"] = method
			fh.mu.Lock()
			if p["catalog_only"] == true {
				digest, probe := fh.catalogDigest, fh.onCatalog
				fh.onCatalog = nil
				fh.mu.Unlock()
				if probe != nil {
					probe()
				}
				return map[string]any{"catalog_digest": digest}, nil
			}
			fh.mcp = append(fh.mcp, p)
			tools := slices.Clone(fh.mcpTools)
			fh.mu.Unlock()
			if method == "mcp.tools" {
				if tools == nil {
					tools = []proto.Tool{}
				}
				return map[string]any{"tools": tools}, nil
			}
			return proto.TextResult("ok", false), nil
		case "interaction.create":
			var p struct {
				Interaction          proto.Interaction `json:"interaction"`
				CodexParentSessionID string            `json:"codex_parent_session_id"`
			}
			_ = json.Unmarshal(params, &p)
			fh.mu.Lock()
			fh.asked = append(fh.asked, p.Interaction)
			answer, onApproval := fh.answer, fh.onApproval
			fh.mu.Unlock()
			if onApproval != nil {
				return onApproval(p.Interaction, p.CodexParentSessionID), nil
			}
			return answer(p.Interaction), nil
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		fh.mu.Lock()
		fh.events, fh.byEvent[event] = append(fh.events, event), append(fh.byEvent[event], string(params))
		fh.mu.Unlock()
		if event == proto.EventModeSet {
			var e proto.ModeSetEvent
			_ = json.Unmarshal(params, &e)
			fh.mu.Lock()
			fh.modeSets = append(fh.modeSets, e)
			fh.mu.Unlock()
			return
		}
		if event == "sessions.changed" {
			var p struct {
				Sessions []proto.Session `json:"sessions"`
			}
			_ = json.Unmarshal(params, &p)
			fh.mu.Lock()
			if fh.pushed == nil {
				fh.pushed = map[string][]pushRow{}
			}
			if fh.pushedSessions == nil {
				fh.pushedSessions = map[string]proto.Session{}
			}
			for _, s := range p.Sessions {
				fh.pushed[s.SessionID] = append(fh.pushed[s.SessionID], pushRow{s.Status, time.Now()})
				fh.pushedSessions[s.SessionID] = s
			}
			fh.mu.Unlock()
			return
		}
		if event != "session.delta" {
			return
		}
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		fh.mu.Lock()
		fh.deltas = append(fh.deltas, p.Text)
		fh.mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return fh
}

func codexTestNode(t testing.TB) *Node {
	n, _ := testNode(t)

	resetSettingsBook(n)
	n.transcriptMetaCache.ClearMetaAndScans()
	n.logger = log.New(io.Discard, "", 0)
	return n
}

const testThread = "01a19300-7e92-7073-9bb8-d2ad3126f328"

// The effort left to the model (auto) is no effort in turn/start: Codex takes only its own levels.
func TestCodexTurnWithoutEffortOnAuto(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	rollout := filepath.Join(t.TempDir(), "rollout-2026-11-01T01-27-25-"+testThread+".jsonl")
	_ = os.WriteFile(rollout, []byte(`{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"`+testThread+`","cwd":"`+cwd+`"}}`+"\n"), 0o600)
	_, c, f := newFakeCodex(t, n, cwd)
	f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread, "path": rollout}}
	f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
	ctx := context.Background()
	if err := n.openAssistantCodex(ctx, c, "", cwd, false); err != nil {
		t.Fatal(err)
	}
	n.noteModes(testThread, "default", effortAuto)
	if err := askCodex(ctx, n, c, "", "你好", nil); err != nil {
		t.Fatal(err)
	}
	ts := f.sent("turn/start")
	if len(ts) != 1 {
		t.Fatalf("turn/start sent %d times", len(ts))
	}
	var turn map[string]any
	_ = json.Unmarshal(ts[0].Params, &turn)
	if _, ok := turn["effort"]; ok {
		t.Fatalf("turn/start carries effort %v for auto", turn["effort"])
	}
}

func TestCodexStartAndTurns(t *testing.T) {
	n := codexTestNode(t)
	// Notifications read this directory too; configure it before starting the transport.
	n.dir = t.TempDir()
	fh := withFakeHub(t, n)
	cwd := t.TempDir()
	rollout := filepath.Join(t.TempDir(), "rollout-2026-11-01T01-27-25-"+testThread+".jsonl")
	_ = os.WriteFile(rollout, []byte(`{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"`+testThread+`","cwd":"`+cwd+`"}}`+"\n"), 0o600)
	p, c, f := newFakeCodex(t, n, cwd)
	f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread, "path": rollout}}
	f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}

	ctx, queued := withSendQueued(t.Context())
	if err := n.openAssistantCodex(ctx, c, "", cwd, false); err != nil {
		t.Fatal(err)
	}
	if p.ID() != testThread || n.transcriptPath(testThread) != rollout || c.ThreadTitle() == nil {
		t.Fatalf("thread not adopted: id %q path %q naming %t", p.ID(), n.transcriptPath(testThread), c.ThreadTitle() != nil)
	}
	var start struct {
		Params struct {
			Cwd, ApprovalPolicy, Sandbox, DeveloperInstructions string
		}
	}
	b, _ := json.Marshal(f.sent("thread/start")[0])
	_ = json.Unmarshal(b, &start)
	// No mode selected: keep the launcher's policy until the app makes an explicit choice below.
	if start.Params.ApprovalPolicy != "" || start.Params.Sandbox != "" || !strings.HasPrefix(start.Params.DeveloperInstructions, "# Memory") ||
		strings.Contains(start.Params.DeveloperInstructions, "snapshot") { // the snapshot goes with each message, not here
		t.Fatalf("thread/start params %+v", start.Params)
	}
	if roots := f.sent("skills/extraRoots/set"); len(roots) != 1 || !strings.Contains(string(roots[0].Params), filepath.Join(cwd, ".claude", "skills")) {
		t.Fatalf("skills root not set: %v", roots)
	}

	// Idle: a new turn, with the mode and effort the app chose.
	n.noteModes(testThread, "auto", "high")
	if err := askCodex(ctx, n, c, "<persona-context>\nx\n</persona-context>", "你好", nil); err != nil {
		t.Fatal(err)
	}
	ts := f.sent("turn/start")
	if *queued || len(ts) != 1 {
		t.Fatalf("turn/start sent %d times, queued=%t", len(ts), *queued)
	}
	var turn map[string]any
	_ = json.Unmarshal(ts[0].Params, &turn)
	if in, _ := turn["input"].([]any); len(in) != 2 || in[0].(map[string]any)["text"] != "<persona-context>\nx\n</persona-context>" || in[1].(map[string]any)["text"] != "你好" {
		t.Fatalf("input %v: the live context first, then the message", turn["input"])
	}
	sb, _ := turn["sandboxPolicy"].(map[string]any)
	if turn["approvalPolicy"] != "on-request" || turn["effort"] != "high" || sb["type"] != "workspaceWrite" || sb["networkAccess"] != false {
		t.Fatalf("turn/start params %v", turn)
	}

	// Streaming text and the turn's state.
	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}}})
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{"type": "agentMessage", "id": "m1"}}})
	for _, d := range []string{"Hi", ",", " nice"} {
		f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "itemId": "m1", "delta": d}})
	}
	waitFor(t, "live text", func() bool {
		return nowOf(p).Partial == "Hi, nice" && p.Turning()
	})

	// While the turn runs a message is steered into it.
	if err := askCodex(ctx, n, c, "", "再补一句", nil); err != nil {
		t.Fatal(err)
	}
	st := f.sent("turn/steer")
	if *queued || len(st) != 1 || !strings.Contains(string(st[0].Params), `"expectedTurnId":"turn-1"`) || len(f.sent("turn/start")) != 1 {
		t.Fatalf("steer: %v, starts %d, queued=%t", st, len(f.sent("turn/start")), *queued)
	}

	// Stop interrupts the turn instead of killing the process.
	if err := c.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	if it := f.sent("turn/interrupt"); len(it) != 1 || !strings.Contains(string(it[0].Params), `"turnId":"turn-1"`) {
		t.Fatalf("interrupt: %v", it)
	}
	if cl := f.sent("thread/backgroundTerminals/clean"); len(cl) != 1 { // a running command outlives turn/interrupt
		t.Fatalf("background terminals not cleaned: %v", cl)
	}

	f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}}})
	waitFor(t, "turn over", func() bool {
		return !p.Turning() && c.Turn() == ""
	})
	waitFor(t, "live text cleared", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return len(fh.deltas) > 0 && fh.deltas[len(fh.deltas)-1] == ""
	})

	// A photo goes in as a local file the rollout records (and the app shows as a thumbnail).
	if err := askCodex(ctx, n, c, "", "", []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}); err != nil {
		t.Fatal(err)
	}
	last := f.sent("turn/start")
	if !strings.Contains(string(last[len(last)-1].Params), `"type":"localImage"`) {
		t.Fatalf("image not sent as localImage: %s", last[len(last)-1].Params)
	}
}

func TestCodexApprovals(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	n.setPolicy(olCfg(), time.Now().Add(time.Hour)) // a plugin's gated command as the hub hands it over
	cwd := t.TempDir()
	_, _, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })
	command := func(id int, cmd string) string {
		res := f.request(id, "item/commandExecution/requestApproval", map[string]any{"kind": "command", "threadId": testThread,
			"turnId": "turn-1", "itemId": "call_" + string(rune('a'+id)), "command": "/bin/zsh -lc '" + cmd + "'", "cwd": cwd})
		d, _ := res["decision"].(string)
		return d
	}

	// Bypass: everything runs, but a gated command's writes still go to the phone.
	n.noteModes(testThread, proto.ModeBypass, "")
	if d := command(1, "rm -rf build"); d != "accept" || len(fh.interactions()) != 0 {
		t.Fatalf("bypass command: %s, asked %d", d, len(fh.interactions()))
	}
	if d := command(2, "ex GET /me"); d != "accept" || len(fh.interactions()) != 0 {
		t.Fatalf("a gated read: %s, asked %d", d, len(fh.interactions()))
	}
	if d := command(3, `ex POST /conversations/7123/messages {"text":"hi"}`); d != "accept" {
		t.Fatalf("a gated write the phone allowed: %s", d)
	}
	if ix := fh.interactions(); len(ix) != 1 || ix[0].ToolName != "示例" || ix[0].SessionID != testThread || !ix[0].WriteOperation {
		t.Fatalf("a gated write not confirmed and classified on the phone: %+v", ix)
	}
	// Confirmed whole (a command the gate cannot follow): "Always allow in this session" remembers nothing for it, nor does the hub.
	if ix := fh.interactions(); len(ix[0].AlwaysKeys) != 0 {
		t.Fatalf("whole command's always keys: %q", ix[0].AlwaysKeys)
	}

	// Default: other commands are asked about; a refusal with words goes back to the model.
	n.noteModes(testThread, "default", "")
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution {
		no := false
		return proto.Resolution{Allow: &no, Message: "别删"}
	}
	fh.mu.Unlock()
	if d := command(4, "rm -rf build"); d != "decline" {
		t.Fatalf("refused command: %s", d)
	}
	ix := fh.interactions()
	if len(ix) != 2 || ix[1].ToolName != "Bash" || ix[1].Summary != "rm -rf build" {
		t.Fatalf("command card: %+v", ix[len(ix)-1])
	}
	if !slices.Equal(ix[1].AlwaysKeys, []string{"codex-command:rm -rf build"}) { // acceptForSession: this command
		t.Fatalf("command card's always keys: %q", ix[1].AlwaysKeys)
	}
	waitFor(t, "refusal passed on", func() bool {
		s := f.sent("turn/steer")
		return len(s) == 1 && strings.Contains(string(s[0].Params), "别删") && strings.Contains(string(s[0].Params), `"owner-refusal:`)
	})

	// MCP tool calls: Persona's own run unasked, others are asked about.
	elicit := func(id int, server string) string {
		res := f.request(id, "mcpServer/elicitation/request", map[string]any{"threadId": testThread, "turnId": "turn-1",
			"serverName": server, "mode": "form", "message": "Allow?", "requestedSchema": map[string]any{"type": "object"},
			"_meta": map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_params": map[string]any{"text": "x"}}})
		a, _ := res["action"].(string)
		return a
	}
	if a := elicit(5, "persona"); a != "accept" || len(fh.interactions()) != 2 {
		t.Fatalf("persona tool: %s, asked %d", a, len(fh.interactions()))
	}
	if a := elicit(6, "other"); a != "decline" || len(fh.interactions()) != 3 {
		t.Fatalf("other tool: %s, asked %d", a, len(fh.interactions()))
	}

	// File changes: acceptEdits accepts them.
	n.noteModes(testThread, "acceptEdits", "")
	res := f.request(7, "item/fileChange/requestApproval", map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "fc1"})
	if res["decision"] != "accept" || len(fh.interactions()) != 3 {
		t.Fatalf("acceptEdits file change: %v", res)
	}
	command(10, `ex POST /conversations/7123/messages {"text":"hi"}`) // the gate asks by itself, and the words stay the owner's
	waitFor(t, "every refusal passed on as the owner's", func() bool {
		return len(f.sent("turn/steer")) == 3 && strings.Count(fmt.Sprintf("%+v", f.sent("turn/steer")), "owner-refusal:") == 3
	})

	// request_user_input: the phone's question card, answers by question id.
	fh.mu.Lock()
	fh.answer = func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "蓝色"}}
	}
	fh.mu.Unlock()
	res = f.request(8, "item/tool/requestUserInput", map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "q1",
		"isBlocking": true, "questions": []any{map[string]any{"id": "color", "header": "颜色", "question": "选哪个？",
			"options": []any{map[string]any{"label": "蓝色", "description": ""}, map[string]any{"label": "红色", "description": ""}}}}})
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"color":{"answers":["蓝色"]}`) {
		t.Fatalf("answers: %s", b)
	}
	if ix := fh.interactions(); ix[len(ix)-1].Kind != proto.IxQuestion || len(ix[len(ix)-1].Questions[0].Options) != 2 {
		t.Fatalf("question card: %+v", ix[len(ix)-1])
	}

	// Anything else is refused as a JSON-RPC error, not left hanging.
	f.push(map[string]any{"id": 9, "method": "attestation/generate", "params": map[string]any{}})
	waitFor(t, "unknown request answered", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		r, ok := f.replies["9"]
		return ok && r.Error != nil
	})
}

func TestCodexArgsAndShell(t *testing.T) {
	args := codexTestNode(t).codexAssistantArgs("proc-ab", false)
	if slices.Contains(args, "-c") || slices.Contains(args, "--config") {
		t.Fatalf("unexpected process overrides: %q", args)
	}
	if sh := codexShell("cx_gpt"); !strings.Contains(sh, `codex "$@" app-server "${__persona_args[@]}"`) || !strings.HasSuffix(sh, "cx_gpt") {
		t.Errorf("shell: %s", sh)
	}
}

func TestResolveAssistantKey(t *testing.T) {
	n := codexTestNode(t)
	p := testProc(agentexec.ProcessStart{ID: testThread})
	n.processes.Register("", "proc-1", p)
	for key, want := range map[string]string{"proc-1": testThread, "proc-unknown": "proc-unknown", testThread: testThread} {
		if got := n.resolveAssistantKey(key); got != want {
			t.Errorf("%s → %s, want %s", key, got, want)
		}
	}
}

func codexSandboxPolicy(mode, memDir string) map[string]any {
	return codexapptest.SandboxPolicy(mode, memDir)
}

func TestModeFromCodex(t *testing.T) {
	for _, mode := range []string{"default", "auto", "plan", proto.ModeBypass} {
		a, s := codex.ThreadPolicy(mode)
		if got := modelpool.ModeFromCodex(a, s); got != mode {
			t.Errorf("%s → (%s, %s) → %s", mode, a, s, got)
		}
	}
	for sandbox, want := range map[string]string{"danger-full-access": proto.ModeBypass, "read-only": proto.ModePlan} {
		if got := modelpool.ModeFromCodex("untrusted", sandbox); got != want {
			t.Errorf("historical %s read as %q, want %q", sandbox, got, want)
		}
	}
}

// A Codex rollout of the assistant starts with tens of KB of instructions: the first prompt (the title until Codex
// names the thread) is past the first 32 KB.
func TestQuickMetaFindsAFirstPromptPastLongInstructions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-11-01T01-27-25-"+testThread+".jsonl")
	big := strings.Repeat("x", 70*1024)
	lines := []string{
		`{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"` + testThread + `","cwd":"/home/me/.persona/assistant"}}`,
		`{"timestamp":"2026-11-01T00:00:00Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + big + `"}]}}`,
		`{"timestamp":"2026-11-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"今天有什么会"}]}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if m := readQuickMeta(path, st); m.first != "今天有什么会" {
		t.Fatalf("first prompt %q", m.first)
	}
}

// Codex reads and writes the assistant's memory, the one the app's "Memory" page shows (Claude's auto-memory directory):
// its index goes into the instructions, the directory is writable, and writing there is not asked about.
func TestCodexSharesTheAssistantMemory(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	cwd := t.TempDir()
	mem := filepath.Join(t.TempDir(), "memory")
	_ = os.MkdirAll(mem, 0o700)
	_ = os.WriteFile(filepath.Join(mem, "MEMORY.md"), []byte("- [邮箱](mail.md) — 收信在 hub 上\n"), 0o600)
	if got := codexMemoryPrompt(mem); !strings.Contains(got, "- [邮箱](mail.md) — 收信在 hub 上") || !strings.Contains(got, mem) {
		t.Fatalf("memory prompt lacks the index or the directory:\n%s", got)
	}
	if got := codexMemoryPrompt(t.TempDir()); !strings.Contains(got, "no memories yet") {
		t.Fatalf("empty memory: %s", got)
	}
	if p := codexSandboxPolicy("default", mem); p["writableRoots"].([]string)[0] != mem {
		t.Fatalf("memory not writable: %v", p)
	}

	_, c, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{MemDir: mem, Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })
	change := func(id int, item string, paths ...string) string {
		var changes []any
		for _, p := range paths {
			changes = append(changes, map[string]any{"path": p})
		}
		f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{"type": "fileChange", "id": item, "changes": changes}}})
		waitFor(t, "file change seen", func() bool { return len(c.ChangedFiles(item)) == len(paths) })
		res := f.request(id, "item/fileChange/requestApproval", map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": item})
		d, _ := res["decision"].(string)
		return d
	}
	n.noteModes(testThread, "default", "")
	// The command is read as a POSIX shell line, which drops an unquoted backslash: the path goes in quoted and with
	// forward slashes, as a shell on Windows takes it too, so the steps below run there as well (#32626).
	res := f.request(9, "item/commandExecution/requestApproval", map[string]any{"kind": "command", "threadId": testThread,
		"turnId": "turn-1", "itemId": "rd", "command": "/bin/zsh -lc 'timeout 20 head -n 50 \"" + filepath.ToSlash(filepath.Join(mem, "MEMORY.md")) + "\"'", "cwd": cwd})
	if res["decision"] != "accept" || len(fh.interactions()) != 0 {
		t.Fatalf("reading the memory: %v, asked %d", res, len(fh.interactions()))
	}
	if d := change(1, "fc1", filepath.Join(mem, "mail.md"), filepath.Join(mem, "MEMORY.md")); d != "accept" || len(fh.interactions()) != 0 {
		t.Fatalf("memory write: %s, asked %d", d, len(fh.interactions()))
	}
	if d := change(2, "fc2", filepath.Join(mem, "x.md"), filepath.Join(cwd, "notes.md")); d != "accept" || len(fh.interactions()) != 1 {
		t.Fatalf("a write outside the memory is asked about: %s, asked %d", d, len(fh.interactions()))
	}
	if d := change(3, "fc3", filepath.Join(mem, "..", "evil.md")); len(fh.interactions()) != 2 {
		t.Fatalf("a path climbing out of the memory is asked about: %s, asked %d", d, len(fh.interactions()))
	}
	n.noteModes(testThread, "plan", "")
	if change(4, "fc4", filepath.Join(mem, "y.md")); len(fh.interactions()) != 3 {
		t.Fatalf("plan mode writes nothing unasked: asked %d", len(fh.interactions()))
	}
}

func checkAssistantCodexFeatures(t *testing.T, args []string, want map[string]string) {
	t.Helper()
	got := make(map[string]string)
	for index, arg := range args {
		if strings.HasPrefix(arg, "features.") {
			t.Errorf("legacy feature override: %q", arg)
		}
		if arg == "--enable" || arg == "--disable" {
			got[args[index+1]] = arg
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("feature flags = %v, want %v", got, want)
	}
}

func TestCodexAssistantInheritsAppsPolicy(t *testing.T) {
	n := codexTestNode(t)
	checkAssistantCodexFeatures(t, n.codexAssistantArgs("proc-test", false), map[string]string{"memories": "--disable", "mcp_tool_list_changed": "--enable"})
}

// Codex's macOS sandbox refuses a writable root with a symlink in it, so the workspace and the memory directory reach
// it resolved (#1751): .persona may be a symlink to a user-chosen state directory,
// and the Claude config directory is often a link into dotfiles. Plain directories go as they are.
func TestCodexGetsRealWritableRoots(t *testing.T) {
	noLinks := func(what, p string) {
		t.Helper()
		if real, err := filepath.EvalSymlinks(p); err != nil || real != p {
			t.Fatalf("%s %s has a symlink in it (real %s, %v)", what, p, real, err)
		}
	}
	for _, linked := range []bool{true, false} {
		t.Run(map[bool]string{true: "symlinked", false: "plain"}[linked], func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			n := codexTestNode(t)
			withFakeHub(t, n)
			home := n.home
			cwd := filepath.Join(home, ".persona", "assistant")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			claude := filepath.Join(home, ".claude")
			if linked {
				if err := os.Rename(filepath.Join(home, ".persona"), filepath.Join(home, "state")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("state", filepath.Join(home, ".persona")); err != nil {
					t.Fatal(err)
				}
				cwd = filepath.Join(home, ".persona", "assistant")
				claude = filepath.Join(home, "dotfiles", "claude")
				if err := os.Symlink(claude, filepath.Join(home, ".claude")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Join(claude, "projects"), 0o700); err != nil {
				t.Fatal(err)
			}

			real := func(p string) string {
				t.Helper()
				r, err := filepath.EvalSymlinks(p)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			root, mem := n.codexDirs(cwd)
			noLinks("workspace", root)
			noLinks("memory", mem)
			if want := real(cwd); root != want {
				t.Fatalf("workspace %s, want %s", root, want)
			}
			shown := n.memoryOwner().Dir(cwd) // the one the app's "Memory" page shows, maybe through a link
			if want := real(shown); mem != want {
				t.Fatalf("memory %s, want %s", mem, want)
			}
			// A path written through the link (an older turn's) is still inside the memory, and nothing climbs out.
			// The command is a POSIX shell line: the path goes in quoted and with forward slashes, as on Windows too (#32626).
			if !nodeassistant.ReadsOnlyMemory("cat \""+filepath.ToSlash(filepath.Join(shown, "MEMORY.md"))+"\"", root, mem) || !sessionassistant.UnderMemory([]string{filepath.Join(shown, "new.md")}, root, mem) ||
				sessionassistant.UnderMemory([]string{filepath.Join(shown, "..", "evil.md")}, root, mem) {
				t.Fatalf("memory paths through %s are not matched against %s", shown, mem)
			}

			p, c, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{MemDir: mem})
			f.results["thread/resume"] = map[string]any{"thread": map[string]any{"id": testThread}}
			f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
			ctx := context.Background()
			if err := n.openAssistantCodex(ctx, c, testThread, root, true); err != nil {
				t.Fatal(err)
			}
			params := func(method string, v any) {
				t.Helper()
				sent := f.sent(method)
				if len(sent) != 1 {
					t.Fatalf("%s sent %d times", method, len(sent))
				}
				if err := json.Unmarshal(sent[0].Params, v); err != nil {
					t.Fatal(err)
				}
			}
			var resume struct{ Cwd, ThreadID string }
			params("thread/resume", &resume)
			if resume.ThreadID != testThread {
				t.Fatalf("resumed %q, want the old thread", resume.ThreadID)
			}
			noLinks("thread cwd", resume.Cwd)
			if p.StartedWith().Cwd != cwd {
				t.Fatalf("the session's cwd changed to %s", p.StartedWith().Cwd)
			}
			n.noteModes(testThread, "default", "")
			if err := askCodex(ctx, n, c, "", "看一下", nil); err != nil {
				t.Fatal(err)
			}
			var turn struct {
				SandboxPolicy struct{ WritableRoots []string }
			}
			params("turn/start", &turn)
			if roots := turn.SandboxPolicy.WritableRoots; len(roots) != 1 || roots[0] != mem {
				t.Fatalf("writable roots %v, want the memory directory %s", roots, mem)
			}
		})
	}
}

// A Codex assistant turn that fails on the model service reports its error and kind on the session until the next turn
// starts (#2571).
func TestAssistantCodexTurnError(t *testing.T) {
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{"cx_test": "codex"})
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{}}, nil // no fallback after the same-model retry
	}
	t.Cleanup(func() { assistantRecoveryModels = models })
	cwd := t.TempDir()
	p, _, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread}, func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})

	turn := func(id string) {
		f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": id, "status": "inProgress"}}})
		waitFor(t, "turn "+id+" runs", func() bool {
			return p.Turning()
		})
	}
	end := func(id, status string, err any) {
		f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread,
			"turn": map[string]any{"id": id, "status": status, "error": err}}})
		waitFor(t, "turn "+id+" ends", func() bool {
			return !p.Turning()
		})
	}
	session := func() proto.Session {
		list := n.assistantSessionsIn(nil)
		for _, s := range list {
			if s.SessionID == testThread {
				return s
			}
		}
		t.Fatal("session not found")
		return proto.Session{}
	}

	turn("t1")
	transient := map[string]any{"message": "unexpected status 503", "codexErrorInfo": map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 503}}}
	f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread,
		"turn": map[string]any{"id": "t1", "status": "failed", "error": transient}}})
	waitFor(t, "transient failure published", func() bool { return session().TurnError != "" })
	if got := f.sent("turn/start"); len(got) != 0 {
		t.Fatalf("node retried instead of awaiting manager: %+v", got)
	}
	if s := session(); s.TurnError != "unexpected status 503" || s.TurnErrorKind != proto.TurnErrorTransient {
		t.Fatalf("transient failure: %+v", s)
	}

	turn("t2")
	if s := session(); s.TurnError != "" || s.TurnErrorKind != "" {
		t.Fatalf("new turn still has error: %q, %q", s.TurnError, s.TurnErrorKind)
	}
	end("t2", "failed", map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"})
	if s := session(); s.TurnError != "You've hit your usage limit." || s.TurnErrorKind != proto.TurnErrorUsageLimit {
		t.Fatalf("usage limit error: %q, %q", s.TurnError, s.TurnErrorKind)
	}

	turn("t3")
	end("t3", "failed", nil)
	if s := session(); s.TurnError != transcript.CodexTurnFailed {
		t.Fatalf("failed with no error: %q", s.TurnError)
	}

	turn("t4")
	end("t4", "interrupted", map[string]any{"message": "interrupted"})
	if s := session(); s.TurnError != "" {
		t.Fatalf("interrupted turn should have no error: %q", s.TurnError)
	}

	turn("t5")
	end("t5", "completed", nil)
	if s := session(); s.TurnError != "" {
		t.Fatalf("completed turn: %q", s.TurnError)
	}
}

func TestAssistantCodexStartRejectsInvalidConfigModel(t *testing.T) {
	t.Run("empty model fails fast when init CodexHome config has display name", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, c, f := newFakeCodex(t, n, cwd, func(s *procNow) { s.Launcher = "codex" })
		f.results["initialize"] = map[string]any{"codexHome": codexHome}
		f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}}

		err := n.openAssistantCodex(t.Context(), c, "", cwd, false)
		if err == nil || refusalCode(err) != "codex_invalid_config_model" || !strings.Contains(err.Error(), "gpt-6.2-sol") {
			t.Fatalf("got err=%v (code=%q), want codex_invalid_config_model suggesting gpt-6.2-sol", err, refusalCode(err))
		}
		if len(f.sent("thread/start")) != 0 || len(f.sent("thread/resume")) != 0 {
			t.Fatalf("expected fail-fast before thread/start or thread/resume")
		}
	})

	t.Run("explicit model bypasses invalid config.toml model", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, c, f := newFakeCodex(t, n, cwd, func(v *procNow) { v.Launcher = "codex"; v.Model.Model = "gpt-6.2-sol" })
		f.results["initialize"] = map[string]any{"codexHome": codexHome}
		f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}}

		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatalf("explicit model failed: %v", err)
		}
		if len(f.sent("thread/start")) != 1 {
			t.Fatalf("expected thread/start call, got %d", len(f.sent("thread/start")))
		}
	})
}

func TestAssistantCodexResumeUnarchivesArchivedThreadOnce(t *testing.T) {
	t.Run("unarchives once and retries resume successfully", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		resumes := 0
		f.mu.Lock()
		f.onCall = func(method string, params json.RawMessage) (any, *nodekit.CodexError, bool) {
			switch method {
			case "thread/resume":
				resumes++
				if resumes == 1 {
					return nil, &nodekit.CodexError{Code: -32600, Message: "session " + testThread + " is archived"}, true
				}
				return map[string]any{"thread": map[string]any{"id": testThread}}, nil, true
			case "thread/unarchive":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(params, &p)
				if p.ThreadID != testThread {
					return nil, &nodekit.CodexError{Code: -32602, Message: "wrong threadId"}, true
				}
				return map[string]any{}, nil, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()

		if err := n.openAssistantCodex(t.Context(), c, testThread, cwd, true); err != nil || c.ThreadTitle() != nil {
			t.Fatalf("resume after unarchive: %v, naming enabled = %t", err, c.ThreadTitle() != nil)
		}
		if got := len(f.sent("thread/unarchive")); got != 1 {
			t.Fatalf("thread/unarchive calls = %d, want 1", got)
		}
		if got := len(f.sent("thread/resume")); got != 2 {
			t.Fatalf("thread/resume calls = %d, want 2", got)
		}
	})

	t.Run("returns clear error when thread/unarchive fails or is unsupported", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		f.mu.Lock()
		f.onCall = func(method string, _ json.RawMessage) (any, *nodekit.CodexError, bool) {
			switch method {
			case "thread/resume":
				return nil, &nodekit.CodexError{Code: -32600, Message: "session " + testThread + " is archived"}, true
			case "thread/unarchive":
				return nil, &nodekit.CodexError{Code: -32601, Message: "method not found"}, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()

		err := n.openAssistantCodex(t.Context(), c, testThread, cwd, true)
		if err == nil || !strings.Contains(err.Error(), "could not be unarchived") || !strings.Contains(err.Error(), "method not found") {
			t.Fatalf("err = %v, want clear unarchive failure", err)
		}
		if got := len(f.sent("thread/unarchive")); got != 1 {
			t.Fatalf("thread/unarchive calls = %d, want 1", got)
		}
		if got := len(f.sent("thread/resume")); got != 1 {
			t.Fatalf("thread/resume calls = %d, want 1 (no retry after failed unarchive)", got)
		}
	})

	t.Run("retries resume at most once even if archived error persists", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		f.mu.Lock()
		f.onCall = func(method string, _ json.RawMessage) (any, *nodekit.CodexError, bool) {
			switch method {
			case "thread/resume":
				return nil, &nodekit.CodexError{Code: -32600, Message: "session " + testThread + " is archived"}, true
			case "thread/unarchive":
				return map[string]any{}, nil, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()

		err := n.openAssistantCodex(t.Context(), c, testThread, cwd, true)
		if err == nil || !strings.Contains(err.Error(), "is archived") {
			t.Fatalf("err = %v, want archived error after single retry", err)
		}
		if got := len(f.sent("thread/unarchive")); got != 1 {
			t.Fatalf("thread/unarchive calls = %d, want 1", got)
		}
		if got := len(f.sent("thread/resume")); got != 2 {
			t.Fatalf("thread/resume calls = %d, want 2", got)
		}
	})

	t.Run("does not unarchive on unrelated -32600 errors", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		f.mu.Lock()
		f.onCall = func(method string, _ json.RawMessage) (any, *nodekit.CodexError, bool) {
			if method == "thread/resume" {
				return nil, &nodekit.CodexError{Code: -32600, Message: "invalid request"}, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()

		if err := n.openAssistantCodex(t.Context(), c, testThread, cwd, true); err == nil {
			t.Fatal("expected error")
		}
		if got := len(f.sent("thread/unarchive")); got != 0 {
			t.Fatalf("thread/unarchive called %d times on non-archived error", got)
		}
	})

	t.Run("unarchives mapped c0de session using raw Codex threadId", func(t *testing.T) {
		customHome := nodeassistant.ScopePath(t.TempDir())
		n := codexTestNode(t)
		cwd := t.TempDir()
		p, c, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{ResumeHome: customHome, ResumeThread: testThread})
		publicID := codexSourceID(customHome, testThread, n.codexHome())
		if !strings.HasPrefix(publicID, "c0de-") || publicID == testThread {
			t.Fatalf("publicID = %q, want mapped c0de-... ID distinct from %q", publicID, testThread)
		}
		resumes := 0
		f.mu.Lock()
		f.results["initialize"] = map[string]string{"codexHome": customHome}
		f.onCall = func(method string, params json.RawMessage) (any, *nodekit.CodexError, bool) {
			switch method {
			case "thread/resume":
				var rp struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(params, &rp)
				if rp.ThreadID != testThread {
					return nil, &nodekit.CodexError{Code: -32602, Message: "wrong resume threadId: " + rp.ThreadID}, true
				}
				resumes++
				if resumes == 1 {
					return nil, &nodekit.CodexError{Code: -32600, Message: "session " + testThread + " is archived"}, true
				}
				return map[string]any{"thread": map[string]any{"id": testThread}}, nil, true
			case "thread/unarchive":
				var up struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(params, &up)
				if up.ThreadID != testThread {
					return nil, &nodekit.CodexError{Code: -32602, Message: "wrong unarchive threadId: " + up.ThreadID}, true
				}
				return map[string]any{}, nil, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()

		if err := n.openAssistantCodex(t.Context(), c, publicID, cwd, true); err != nil {
			t.Fatalf("resume mapped c0de session after unarchive failed: %v", err)
		}
		if got := len(f.sent("thread/unarchive")); got != 1 {
			t.Fatalf("thread/unarchive calls = %d, want 1", got)
		}
		if got := len(f.sent("thread/resume")); got != 2 {
			t.Fatalf("thread/resume calls = %d, want 2", got)
		}
		if p.ID() != publicID {
			t.Fatalf("p.id = %q, want public mapped ID %q", p.ID(), publicID)
		}
	})
}

func TestVisitorCodexExcludesOwnerMemory(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{VisitorID: "prebound", MemDir: t.TempDir()}, func(s *procNow) { s.Visitor = true })
	f.results["config/read"] = map[string]any{"config": map[string]any{"mcp_servers": map[string]any{"personal": map[string]any{}}}}
	writeNote(t, c.StartedWith().MemDir, "MEMORY.md", "private-synthetic-marker", time.Time{})
	f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}, "approvalPolicy": "never", "sandbox": map[string]any{"type": "readOnly"}}
	f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "first", "status": "inProgress"}}
	if err := n.openAssistantCodex(t.Context(), c, "", p.StartedWith().Cwd, false); err != nil {
		t.Fatal(err)
	}
	raw := string(f.sent("thread/start")[0].Params)
	if strings.Contains(raw, "private-synthetic-marker") || strings.Contains(raw, "MEMORY.md") || !strings.Contains(raw, "read-only") || !strings.Contains(raw, "prebound") || !strings.Contains(raw, `"mcp_servers.personal.enabled":false`) {
		t.Error("visitor received owner memory or writable permissions")
	}
	if !strings.Contains(raw, `"mcp_servers.persona.tools.larkx_guest_reply.approval_mode":"approve"`) || strings.Count(raw, `approval_mode":"approve"`) != 1 {
		t.Error("only the reviewed guest reply tool should be preapproved")
	}
	if st, ok := recordtest.Get(n.state, p.ID()); !ok || !st.Visitor {
		t.Error("thread published before its visitor mark")
	}
	n.noteModes(p.ID(), proto.ModeBypass, "")
	if err := askCodex(t.Context(), n, c, "", "follow up", nil); err != nil {
		t.Fatal(err)
	}
	turn := string(f.sent("turn/start")[0].Params)
	if !strings.Contains(turn, "readOnly") || strings.Contains(turn, c.StartedWith().MemDir) {
		t.Error("follow-up turn escaped visitor policy")
	}
	for _, method := range []string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval"} {
		result, err := n.decideCodex(t.Context(), c, method, nil)
		if err != nil || result.(map[string]any)["decision"] != "decline" {
			t.Errorf("%s: %v %v", method, result, err)
		}
	}
}

func TestVisitorCodexRejectsUnsafeThread(t *testing.T) {
	for _, reason := range []string{"owner", "different resume"} {
		t.Run(reason, func(t *testing.T) {
			n := codexTestNode(t)
			p, c, f := newFakeCodex(t, n, t.TempDir(), func(s *procNow) { s.Visitor = true })
			id, method := "", "thread/start"
			if reason == "owner" {
				recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: "owner"})
			} else {
				id, method = "other", "thread/resume"
			}
			f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}, "approvalPolicy": "never", "sandbox": map[string]any{"type": "readOnly"}}
			f.results["config/read"] = map[string]any{"config": map[string]any{"mcp_servers": map[string]any{}}}
			if err := n.openAssistantCodex(t.Context(), c, id, p.StartedWith().Cwd, id != ""); err == nil || p.ID() != "" {
				t.Error("published unverified thread")
			}
			st, ok := recordtest.Get(n.state, testThread)
			if st.Visitor || (reason == "owner" && (!ok || st.Cwd != "owner")) {
				t.Error("overwrote existing ownership")
			}
		})
	}
}

func TestCodexPrimaryMemoryStart(t *testing.T) {
	codexapptest.CheckPrimaryMemory(t, func(t *testing.T, off bool, dir string) any {
		n := codexTestNode(t)
		withFakeHub(t, n)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		n.setPolicy(proto.AssistantLark{PrimaryMemoryWriter: true, AutoMemoryOff: off}, time.Now().Add(time.Hour))
		_, c, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{MemDir: dir})
		f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}}
		if err := n.openAssistantCodex(t.Context(), c, "", cwd, false); err != nil {
			t.Fatal(err)
		}
		return f.sent("thread/start")[0]
	})
}

// interruptAssistantEntry runs the management session.interrupt entry, so white-box cases exercise the same owner path
// as the integration tests. It takes no testing.T because callers run it from goroutines.
func interruptAssistantEntry(n *Node, id string) error {
	raw, _ := json.Marshal(map[string]any{"session_id": id})
	_, err := n.handle(context.Background(), "session.interrupt", raw)
	return err
}

// readAssistant has p, started on n, print what r holds, and returns once it is read.
func (n *Node) readAssistant(p *nodeassistant.Process, r io.Reader) {
	p.Read(n, r)
}

func (n *Node) spawnClaude(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.startClaude(runtime.GOOS, id, cwd, launcher, resume, spare, spawnRound{}, options...)
}

func (n *Node) spawnCodex(cwd, launcher string, spare bool, mode string, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.spawnAssistantAppServer("codex", "", cwd, launcher, false, spare, mode, options...)
}

// failTurn has p's turn fail: its chain is sending the attempt that follows. p need not be its conversation's process now.
func (n *Node) failTurn(p *nodeassistant.Process) *nodeassistant.Attempt {
	owner := &n.processes
	if owner.Session(p.ID()) != p {
		owner = &nodeassistant.Owner{}
		owner.Register(p.ID(), "", p)
	}
	failure := "API Error: 503 no eligible upstream account is currently available"
	verdict := assistantrecovery.ClassifyFailure(true, true, false, false, true, false, "", failure, "", time.Time{}, time.Now(), 0, nil)
	attempt, _ := n.recoveries().Next(owner, p, nil, nodeassistant.NewFailure(failure, nil), verdict)
	return attempt
}

// retried has p's turn fail and go out once more on its model, and then fail and go on to each of models in turn.
func (n *Node) retried(p *nodeassistant.Process, models ...string) *nodeassistant.Recovery {
	attempt := n.failTurn(p)
	for _, model := range models {
		attempt.Sent()
		attempt.Ended()
		attempt = n.failTurn(p)
		attempt.Switch(&n.processes, proto.LauncherModels{Models: []proto.AgentModel{{ID: model}}}, assistantrecovery.Fit{})
	}
	attempt.Sent()
	attempt.Ended()
	return attempt.Recovery()
}

// residentOf has nodes be connections of one resident node, one after the other.
func residentOf(nodes ...*Node) *residentShare {
	k := newResidentShare()
	for _, n := range nodes {
		k.joins(n)
	}
	return k
}

// holder is the process the next connection finds for conversation id, nil for none.
func (r *residentShare) holder(id string) *nodeassistant.Process {
	return nodeassistant.NewSeat(r.kept, nil, &nodeassistant.Owner{}, nil).Holder(id)
}

// leaves hands n's conversations over at once, and returns the processes that cannot go on.
func (n *Node) leaves() []*nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.seat().HandOver()
}

// noSendEffects is a message no node keeps records of.
type noSendEffects struct{}

func (noSendEffects) TurnBegins(*nodeassistant.Process)                                {}
func (noSendEffects) Reordered(*nodeassistant.Process)                                 {}
func (noSendEffects) Written(context.Context, *nodeassistant.Process, time.Time, bool) {}

// tellClaude puts in to p as a send does once it has the process, and leaves an idle p idle: these cases are about the
// message, not its turn. urgent: ahead of what waits.
func tellClaude(p *nodeassistant.Process, in agentexec.ProcessInput, urgent ...bool) error {
	target, err := new(nodeassistant.Owner).Bind(p.ID(), nodeassistant.Input{})
	if err != nil {
		return err
	}
	target.WentOnWith(p.ID(), p)
	target.ThroughClaude(noSendEffects{}, "", p.Runs(), nil, false, in, len(urgent) > 0, "", nodeassistant.StartTries{})
	target.Tries(false, nil)
	if !p.Turning() {
		defer p.ReleaseTurn()
	}
	_, err = target.Send(context.Background(), target.Binding(), agentexec.SendRequest{})
	return err
}

// bound is a request for conversation id, as the admission of a message makes it.
func bound(n *Node, id string) nodeassistant.Target {
	target, _, err := n.resolveAssistant(context.Background(), id, n.assistantInput(time.Time{}))
	if err != nil {
		panic(err)
	}
	return target
}

// askCodex puts one message to c as a send does once it has the process.
func askCodex(ctx context.Context, n *Node, c *nodeassistant.CodexConn, live, text string, images []proto.Image, skills ...assistantskills.Entry) error {
	p, target := c.Process(), bound(n, c.Process().ID())
	target.WentOnWith(p.ID(), p)
	target.ThroughCodex(assistantCodexSend{n}, sessionexec.SendTrace(ctx), p.Runs(), nil, false, false, sessionassistant.QueuesExplicitly(ctx), skills)
	_, err := target.Send(ctx, target.Binding(), agentexec.SendRequest{Delivery: agentexec.Delivery{Text: text, Images: images}, Context: live})
	return err
}

// retires has a message that wanted other tools join p while it works, so p is let go once it settled.
func retires(t *testing.T, n *Node, p *nodeassistant.Process) {
	t.Helper()
	target := bound(n, p.ID())
	target.WentOnWith(p.ID(), p)
	if until, err := target.GoesInto(nodeassistant.SentBy(false, false, false, false), p.Runs(), agentexec.ReplacementAsk{OtherTools: true}, agentexec.ReplacementNeed{}, false); err != nil || until == "" {
		t.Fatalf("the process stays (%q, %v)", until, err)
	}
}
