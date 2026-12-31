package sessionops_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/proto"
)

// appServer is a Codex app-server that has one thread loaded.
type appServer struct {
	n    *testNode
	http *httptest.Server
	name string // the thread's name, which tells whose row the manager sees

	mu         sync.Mutex
	socket     *websocket.Conn
	turn       string   // the turn that runs in the thread, "" none
	parent     string   // the thread it is a subagent of, "" none
	interrupts []string // the parameters of each turn/interrupt
	refusal    any      // the error a turn/interrupt is answered with, nil for none
	hangsUp    bool     // a turn/interrupt closes the connection instead of an answer

	waits   bool                     // the turn waits for an approval
	moves   []string                 // each request that puts something into the thread, "method params", in order
	resumed []string                 // the parameters of each thread/resume
	settled []string                 // the parameters of each thread/settings/update
	skills  []map[string]any         // what skills/list finds
	says    map[string]any           // by method: the whole answer, {"error": …} or {"result": …}, instead of the usual one
	samples int                      // how often it was asked what the user may say next
	drops   map[string]bool          // the methods that close the connection instead of an answer
	holds   map[string]chan struct{} // the methods answered only once the channel is closed
}

const thread = "11111111-2222-4333-8444-555555555555"

// startAppServer starts an app-server whose thread already runs turn, or none.
func (n *testNode) startAppServer(name, turn string) *appServer {
	s := &appServer{n: n, name: name, turn: turn}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	n.t.Cleanup(s.stop)
	return s
}

// as is the app-server's entry in the node's configuration.
func (s *appServer) as(id string) proto.CodexServer {
	return proto.CodexServer{ID: id, Home: s.n.codexHome, Endpoint: "ws" + strings.TrimPrefix(s.http.URL, "http")}
}

// joined waits until the node is connected to the app-server and its thread is the one the manager sees.
func (s *appServer) joined() {
	s.n.t.Helper()
	s.n.untilRow("the thread on "+s.name, thread, func(row proto.Session) bool {
		return row.Title == s.name && row.Capabilities != nil && row.Capabilities.Send
	})
}

// begin starts a turn in the thread while the node is connected, and waits until the manager can stop it.
func (s *appServer) begin(turn string) {
	s.n.t.Helper()
	s.mu.Lock()
	s.turn = turn
	socket := s.socket
	s.mu.Unlock()
	write(socket, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": thread, "turn": map[string]any{"id": turn}}})
	s.n.untilRow("a turn on "+s.name, thread, func(row proto.Session) bool {
		return row.Capabilities != nil && row.Capabilities.Interrupt
	})
}

// end ends the turn, and waits until the manager sees the thread at rest. The
// idle thread projects as done before any turn starts, so wait for the turn to
// be running first: only the turn/completed event can then move the row to done.
func (s *appServer) end(turn string) {
	s.n.t.Helper()
	s.n.untilRow("the turn on "+s.name, thread, func(row proto.Session) bool { return row.Status == proto.StatusWorking })
	s.mu.Lock()
	s.turn = ""
	socket := s.socket
	s.mu.Unlock()
	write(socket, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": thread, "turn": map[string]any{"id": turn, "status": "completed"}}})
	s.n.untilRow("the turn's end on "+s.name, thread, func(row proto.Session) bool { return row.Status == proto.StatusDone })
}

// tells sends the node an event about the thread.
func (s *appServer) tells(method string, params map[string]any) {
	params["threadId"] = thread
	s.mu.Lock()
	socket := s.socket
	s.mu.Unlock()
	write(socket, map[string]any{"method": method, "params": params})
}

// stop ends the app-server and its connection.
func (s *appServer) stop() {
	s.mu.Lock()
	socket := s.socket
	s.mu.Unlock()
	if socket != nil {
		_ = socket.CloseNow()
	}
	s.http.Close()
}

func (s *appServer) interrupted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.interrupts)
}

func (s *appServer) serve(w http.ResponseWriter, r *http.Request) {
	socket, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer socket.CloseNow()
	s.mu.Lock()
	s.socket = socket
	s.mu.Unlock()
	for {
		_, line, err := socket.Read(r.Context())
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 {
			continue
		}
		answer, hangUp := s.answer(m.Method, m.Params)
		if hangUp {
			return
		}
		answer["id"] = m.ID
		s.mu.Lock()
		hold := s.holds[m.Method]
		s.mu.Unlock()
		if hold != nil {
			go func() { <-hold; write(socket, answer) }()
			continue
		}
		write(socket, answer)
	}
}

// moved is what was put into the thread.
func (s *appServer) moved() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.moves)
}

func (s *appServer) answer(method string, params json.RawMessage) (answer map[string]any, hangUp bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := map[string]any{}
	switch method {
	case "turn/start", "turn/steer", "thread/queue/add", "thread/compact/start":
		s.moves = append(s.moves, method+" "+string(params))
	case "thread/resume":
		s.resumed = append(s.resumed, string(params))
	case "thread/sample":
		s.samples++
	case "thread/settings/update":
		s.settled = append(s.settled, string(params))
	}
	if s.drops[method] {
		return nil, true
	}
	if said, ok := s.says[method].(map[string]any); ok {
		return maps.Clone(said), false
	}
	switch method {
	case "turn/start":
		s.turn = "turn-new"
		result["turn"] = map[string]any{"id": s.turn}
	case "thread/queue/add":
		result["queuedSubmission"] = map[string]any{"id": "queued-1"}
	case "thread/queue/list":
		result["data"] = []any{}
	case "skills/list":
		result["data"] = []any{map[string]any{"cwd": s.n.codexHome, "skills": s.skills, "errors": []any{}}}
	case "initialize":
		result["codexHome"] = s.n.codexHome
	case "thread/loaded/list":
		result["data"] = []string{thread}
	case "thread/read", "thread/resume":
		var read struct {
			IncludeTurns bool `json:"includeTurns"`
		}
		_ = json.Unmarshal(params, &read)
		row := map[string]any{"id": thread, "name": s.name, "cwd": s.n.codexHome, "status": map[string]any{"type": "idle"}}
		if s.parent != "" {
			row["parentThreadId"] = s.parent
		}
		if s.turn != "" {
			flags := []string{}
			if s.waits {
				flags = append(flags, "waitingOnApproval")
			}
			row["status"] = map[string]any{"type": "active", "activeFlags": flags}
			if read.IncludeTurns {
				row["turns"] = []map[string]any{{"id": s.turn, "status": "inProgress"}}
			}
		}
		result["thread"] = row
	case "turn/interrupt":
		s.interrupts = append(s.interrupts, string(params))
		if s.refusal != nil {
			return map[string]any{"error": s.refusal}, false
		}
		return map[string]any{"result": result}, s.hangsUp
	}
	return map[string]any{"result": result}, false
}

func write(socket *websocket.Conn, v any) {
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = socket.Write(ctx, websocket.MessageText, b)
}
