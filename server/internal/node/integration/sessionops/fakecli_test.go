package sessionops_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// standInAt is the environment variable that makes the test's program the process of a CLI the node starts itself. The
// process passes its input and output between the node and the test, at the socket the variable names.
const standInAt = "PERSONA_TEST_STAND_IN_AT"

// interactiveAt is the same for the terminal a Claude Code the user can see runs in, which the node starts as its own
// program.
const interactiveAt = "PERSONA_TEST_INTERACTIVE_AT"

// launched is what the process says first: how the node started it.
type launched struct {
	Args []string `json:"args"`
	Dir  string   `json:"dir"`
	Env  []string `json:"env"`
	PID  int      `json:"pid"`
}

// managedRuns is the environment variable with the program of this computer a provider the manager set up runs on.
const managedRuns = "PERSONA_TEST_MANAGED_RUNS"

// lastWords is the environment variable with a file a stand-in writes a line to as it is told to end, a moment later.
const lastWords = "PERSONA_TEST_LAST_WORDS"

// speaksLast has this process, told to end, write that line. It returns the wait for being told.
func speaksLast(file string) func() {
	told := make(chan os.Signal, 1)
	signal.Notify(told, syscall.SIGTERM)
	return func() {
		<-told
		<-time.After(300 * time.Millisecond) // it takes that long to end
		if f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(`{"type":"last-prompt"}` + "\n")
			_ = f.Close()
		}
	}
}

// becomes is this process going on as another program.
func becomes(program string, args []string) int {
	path, err := exec.LookPath(program)
	if err == nil {
		return execProcess(path, append([]string{path}, args...), os.Environ())
	}
	return 1
}

func standIn(at string, args []string) int {
	if file := os.Getenv(lastWords); file != "" {
		defer speaksLast(file)()
	}
	conn, err := net.Dial("unix", at)
	if err != nil {
		return 1
	}
	dir, _ := os.Getwd()
	if json.NewEncoder(conn).Encode(launched{Args: args, Dir: dir, Env: os.Environ(), PID: os.Getpid()}) != nil {
		return 1
	}
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		_ = conn.(*net.UnixConn).CloseWrite()
	}()
	for lines := bufio.NewReader(conn); ; {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return 0
		}
		if at, ok := bytes.CutPrefix(line, []byte(passesOn)); ok {
			go passOn(strings.TrimSpace(string(at)))
		} else if _, err := os.Stdout.Write(line); err != nil {
			return 0
		}
	}
}

// passesOn begins a line for the process itself: two sockets it is to connect to each other, so that what the test says
// at the first one comes from this process at the second.
const passesOn = "!connect "

func passOn(sockets string) {
	from, to, _ := strings.Cut(sockets, " ")
	test, err := net.Dial("unix", from)
	if err != nil {
		return
	}
	defer test.Close()
	node, err := net.Dial("unix", to)
	if err != nil {
		return
	}
	defer node.Close()
	go func() {
		_, _ = io.Copy(node, test)
		_ = node.Close() // the caller went away
	}()
	_, _ = io.Copy(test, node)
}

// calls is a connection to the socket the node's hooks and tools use, from the process of the CLI.
func (r *cliRun) calls(n *testNode) net.Conn {
	n.t.Helper()
	socket := filepath.Join(testhome.ShortTempDir(n.t), "call.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		n.t.Fatal(err)
	}
	defer listener.Close()
	_ = listener.(*net.UnixListener).SetDeadline(time.Now().Add(patience))
	r.mu.Lock()
	_, _ = r.conn.Write([]byte(passesOn + socket + " " + filepath.Join(n.data(), "hook.sock") + "\n"))
	r.mu.Unlock()
	conn, err := listener.Accept()
	if err != nil {
		n.t.Fatalf("the process did not connect: %v", err)
	}
	n.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// asks is a request from the process of the CLI to the node, and its answer.
func (r *cliRun) asks(n *testNode, request nodeclient.Request) []byte {
	n.t.Helper()
	conn := r.calls(n)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(patience))
	b, _ := json.Marshal(request)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		n.t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		n.t.Fatalf("%s: %v", request.Kind, err)
	}
	return line
}

// cli is a program of this computer whose processes the test answers for.
type cli struct {
	t *testing.T

	mu   sync.Mutex
	runs []*cliRun
}

// cliRun is one process of it.
type cliRun struct {
	launched
	conn  net.Conn
	ended chan struct{} // closed once the node closed its input

	mu sync.Mutex
	in []string // the lines the node wrote
}

// installCLI puts program on this computer. script answers what the node asks of it before it starts a conversation, and
// goes on to exec for one. begins is called for each process, reads for each line the node writes to it.
func (n *testNode) installCLI(program, script string, begins func(*cliRun), reads func(*cliRun, []byte)) *cli {
	n.t.Helper()
	startSystemPATH(n.t)
	c, socket := n.listenCLI(begins, reads)
	exe, err := os.Executable()
	if err != nil {
		n.t.Fatal(err)
	}
	bin := filepath.Join(os.Getenv("HOME"), ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		n.t.Fatal(err)
	}
	fakeexe.WriteMode(n.t, filepath.Join(bin, program), "#!/bin/sh\n"+script+"\n"+standInAt+"="+strconv.Quote(socket)+" exec "+strconv.Quote(exe)+" \"$@\"\n", 0o700)
	return c
}

// listenCLI answers for the processes that connect to the socket it returns.
func (n *testNode) listenCLI(begins func(*cliRun), reads func(*cliRun, []byte)) (*cli, string) {
	n.t.Helper()
	socket := filepath.Join(testhome.ShortTempDir(n.t), "cli.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = listener.Close() })
	c := &cli{t: n.t}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go c.serve(conn, begins, reads)
		}
	}()
	return c, socket
}

func (c *cli) serve(conn net.Conn, begins func(*cliRun), reads func(*cliRun, []byte)) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	first, err := r.ReadBytes('\n')
	run := &cliRun{conn: conn, ended: make(chan struct{})}
	if err != nil || json.Unmarshal(first, &run.launched) != nil {
		return
	}
	defer close(run.ended)
	c.mu.Lock()
	c.runs = append(c.runs, run)
	c.mu.Unlock()
	if begins != nil {
		begins(run)
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		run.mu.Lock()
		run.in = append(run.in, strings.TrimSpace(string(line)))
		run.mu.Unlock()
		reads(run, line)
	}
}

// all is each process so far, the earliest first.
func (c *cli) all() []*cliRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.runs)
}

// last is the newest process.
func (c *cli) last() *cliRun {
	c.t.Helper()
	runs := c.all()
	if len(runs) == 0 {
		c.t.Fatal("the node started no process")
	}
	return runs[len(runs)-1]
}

// says writes one line to the node.
func (r *cliRun) says(v any) {
	b, _ := json.Marshal(v)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = r.conn.Write(append(b, '\n'))
}

// exits ends the process.
func (r *cliRun) exits() { _ = r.conn.Close() }

// read is each line the node wrote that contains part.
func (r *cliRun) read(part string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, line := range r.in {
		if strings.Contains(line, part) {
			out = append(out, line)
		}
	}
	return out
}

// flag is the value after the flag the process was started with, "" when it was not.
func (l launched) flag(name string) string {
	if i := slices.Index(l.Args, name); i >= 0 && i+1 < len(l.Args) {
		return l.Args[i+1]
	}
	return ""
}

// claudeCLI is a Claude Code whose turns the test answers.
type claudeCLI struct {
	*cli
	printed *cli                                                                 // of an interactive one, its processes without a terminal
	begins  func(run *cliRun) bool                                               // a process begins; false when it does not get as far as to listen
	turn    func(run *cliRun, text string)                                       // a message the node wrote; nil answers "ok" and ends the turn
	control func(request map[string]any) (answer map[string]any, refusal string) // a control request; nil accepts it
}

// claudeVersion is the environment variable with the version of Claude Code this computer has, when it is not the usual one.
const claudeVersion = "PERSONA_TEST_CLAUDE_VERSION"

const claudeProbes = `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; *" --version "*) echo "${PERSONA_TEST_CLAUDE_VERSION:-2.1.353} (Claude Code)"; exit 0 ;; *" --no-session-persistence "*) exit 1 ;; esac`

func (n *testNode) installClaude(turn func(run *cliRun, text string)) *claudeCLI {
	n.t.Helper()
	c := &claudeCLI{turn: turn}
	c.cli = n.installCLI("claude", claudeProbes, func(run *cliRun) {
		if c.begins != nil && !c.begins(run) {
			return
		}
		run.says(map[string]any{"type": "system", "subtype": "init"})
	}, c.hears)
	return c
}

// installInteractiveClaude is a Claude Code that runs in a terminal the user can open.
func (n *testNode) installInteractiveClaude(turn func(run *cliRun, text string)) *claudeCLI {
	n.t.Helper()
	c := &claudeCLI{turn: turn, printed: n.installClaude(turn).cli} // the node asks the program itself for its version and account
	var socket string
	c.cli, socket = n.listenCLI(nil, func(run *cliRun, line []byte) {
		if len(run.read("")) == 1 { // how to run it
			run.says(map[string]any{"type": "system", "subtype": "persona_tui_ready"})
			run.says(map[string]any{"type": "system", "subtype": "init"})
			return
		}
		c.hears(run, line)
	})
	n.t.Setenv(interactiveAt, socket)
	return c
}

func (c *claudeCLI) hears(run *cliRun, line []byte) {
	var m struct {
		Type      string         `json:"type"`
		RequestID string         `json:"request_id"`
		Request   map[string]any `json:"request"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch m.Type {
	case "control_request":
		response := map[string]any{"subtype": "success", "request_id": m.RequestID}
		if c.control != nil {
			answer, refusal := c.control(m.Request)
			if refusal != "" {
				response["subtype"], response["error"] = "error", refusal
			} else if answer != nil {
				response["response"] = answer
			}
		}
		run.says(map[string]any{"type": "control_response", "response": response})
	case "user":
		if c.turn != nil {
			c.turn(run, string(m.Message.Content))
			return
		}
		run.answers("ok")
	}
}

// answers is a Claude turn that says text and ends.
func (r *cliRun) answers(text string) {
	r.says(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	r.says(map[string]any{"type": "result", "subtype": "success", "result": text})
}

// users is the messages the node wrote to a Claude process.
func (r *cliRun) users() []string { return r.read(`"type":"user"`) }

// codexCall is a request or a notification the node sent a Codex app-server, or its answer to a request of ours.
type codexCall struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// codexCLI is a Codex whose app-server the test answers.
type codexCLI struct {
	*cli

	mu      sync.Mutex
	results map[string]any                                  // by method; the others get {}
	before  func(run *cliRun, call codexCall) (answer bool) // called before a request is answered; false leaves it unanswered
	calls   []codexCall
	replies map[string]chan codexCall // by the id of a request of ours
}

// installCodex is a Codex whose conversations have the thread codexThread; a turn runs until the test ends it.
func (n *testNode) installCodex() *codexCLI {
	n.t.Helper()
	c := &codexCLI{replies: map[string]chan codexCall{}, results: map[string]any{
		"initialize":    map[string]any{"codexHome": n.codexHome},
		"thread/start":  threadAt(""),
		"thread/resume": threadAt(""),
		"turn/start":    map[string]any{"turn": map[string]any{"id": "turn-1"}},
		"thread/read":   map[string]any{"thread": map[string]any{"id": codexThread, "status": map[string]string{"type": "active"}}},
		"model/list":    map[string]any{"data": []any{}},
		"mcpServerStatus/list": map[string]any{"data": []any{map[string]any{"name": "persona",
			"tools": map[string]any{"kb_search": 1, "kb_get": 1, "decisions_query": 1}}}},
		"thread/backgroundTerminals/list": map[string]any{"data": []any{}},
	}}
	c.cli = n.installCLI("codex", `case " $* " in *" app-server "*) ;; *) exit 0 ;; esac`, nil, c.hears)
	return c
}

// threadAt is Codex's answer to opening the thread codexThread, whose log is at path.
func threadAt(path string) map[string]any {
	return map[string]any{"thread": map[string]any{"id": codexThread, "path": path}, "approvalPolicy": "on-request"}
}

var sandboxTypes = map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}

// opened is that answer with the sandbox the node asked for. Each process after the first has a thread of its own.
func (c *codexCLI) opened(call codexCall, answer map[string]any) map[string]any {
	answer = maps.Clone(answer)
	var params struct {
		Sandbox string `json:"sandbox"`
	}
	_ = json.Unmarshal(call.Params, &params)
	if kind := sandboxTypes[params.Sandbox]; kind != "" && answer["sandbox"] == nil {
		answer["sandbox"] = map[string]any{"type": kind}
	}
	if starts := c.count("thread/start"); call.Method == "thread/start" && starts > 1 {
		answer["thread"] = map[string]any{"id": fmt.Sprintf("019a0000-2000-7000-8000-%012d", starts), "path": ""}
	}
	return answer
}

func (c *codexCLI) count(method string) int { return len(c.got(method)) }

func (c *codexCLI) hears(run *cliRun, line []byte) {
	var call codexCall
	if json.Unmarshal(line, &call) != nil {
		return
	}
	c.mu.Lock()
	if call.Method == "" {
		if reply := c.replies[string(call.ID)]; reply != nil {
			delete(c.replies, string(call.ID))
			reply <- call
		}
		c.mu.Unlock()
		return
	}
	c.calls = append(c.calls, call)
	result, known := c.results[call.Method]
	before := c.before
	c.mu.Unlock()
	if len(call.ID) == 0 || before != nil && !before(run, call) {
		return
	}
	if !known {
		result = map[string]any{}
		if call.Method == "hooks/list" {
			result = run.writeHook(strings.Contains(string(call.Params), "threadId"))
		}
	}
	if says, ok := result.(func(json.RawMessage) any); ok {
		result = says(call.Params)
	}
	if refusal, ok := result.(codexRefusal); ok {
		run.says(map[string]any{"id": call.ID, "error": refusal})
		return
	}
	if answer, ok := result.(map[string]any); ok && (call.Method == "thread/start" || call.Method == "thread/resume") {
		result = c.opened(call, answer)
	}
	run.says(map[string]any{"id": call.ID, "result": result})
}

// boundaryKey is the key of the write hook the process was started with, "" when it has none.
func (r *cliRun) boundaryKey() string {
	words := strings.Fields(r.boundaryCommand())
	if len(words) == 0 {
		return ""
	}
	return words[len(words)-1]
}

var hookCommand = regexp.MustCompile(`command\s*=\s*("(?:[^"\\]|\\.)*")`)

func (r *cliRun) boundaryCommand() string {
	for _, arg := range r.Args {
		if found := hookCommand.FindStringSubmatch(arg); found != nil && strings.Contains(arg, codexhooks.BoundaryMatcher) {
			command, _ := strconv.Unquote(found[1])
			return command
		}
	}
	return ""
}

// writeHook is Codex listing the write hook it was started with. It trusts it once a thread runs with it.
func (r *cliRun) writeHook(inThread bool) any {
	command := r.boundaryCommand()
	if command == "" {
		return map[string]any{}
	}
	trust := "untrusted"
	if inThread {
		trust = "trusted"
	}
	return map[string]any{"data": []any{map[string]any{"hooks": []any{
		map[string]any{"key": "here", "eventName": "preToolUse", "matcher": codexhooks.BoundaryMatcher, "handlerType": "command", "command": command,
			"currentHash": "sha256:sample", "enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds, "source": "sessionFlags", "trustStatus": trust},
		map[string]any{"command": "observer", "enabled": true, "eventName": "preToolUse", "matcher": "", "async": true, "trustStatus": "trusted"},
	}}}}
}

// codexRefusal is an app-server's answer that it will not, noSuchMethod that it does not know what it is asked.
type codexRefusal struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var noSuchMethod = codexRefusal{Code: -32601, Message: "method not found"}

// finds is what the app-server answers this method from now on: a result, a refusal, or a function of the parameters
// that gives one.
func (c *codexCLI) finds(method string, result any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results[method] = result
}

// asks has each request looked at before its answer goes out.
func (c *codexCLI) asks(before func(run *cliRun, call codexCall) (answer bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.before = before
}

// got is the parameters of each call of this method.
func (c *codexCLI) got(method string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, call := range c.calls {
		if call.Method == method {
			out = append(out, string(call.Params))
		}
	}
	return out
}

// tells sends the node an event about the conversation's thread.
func (c *codexCLI) tells(method string, params map[string]any) {
	c.t.Helper()
	if params["threadId"] == nil {
		params["threadId"] = codexThread
	}
	c.last().says(map[string]any{"method": method, "params": params})
}

// ends ends the turn.
func (c *codexCLI) ends(turn, status string) {
	c.t.Helper()
	c.tells("turn/completed", map[string]any{"turn": map[string]any{"id": turn, "status": status}})
}

// requests sends the node a request, whose answer comes on the channel.
func (c *codexCLI) requests(id int, method string, params map[string]any) <-chan codexCall {
	c.t.Helper()
	reply := make(chan codexCall, 1)
	c.mu.Lock()
	c.replies[strconv.Itoa(id)] = reply
	c.mu.Unlock()
	if params["threadId"] == nil {
		params["threadId"] = codexThread
	}
	c.last().says(map[string]any{"id": id, "method": method, "params": params})
	return reply
}

// answered is requests, waiting for the answer.
func (c *codexCLI) answered(id int, method string, params map[string]any) codexCall {
	c.t.Helper()
	select {
	case reply := <-c.requests(id, method, params):
		return reply
	case <-time.After(patience):
		c.t.Fatalf("%s was not answered", method)
		return codexCall{}
	}
}

// startCodex starts an assistant conversation on it with one message, whose turn runs.
func (n *testNode) startCodex(c *codexCLI, more map[string]any) string {
	n.t.Helper()
	params := map[string]any{"launcher": "codex", "cwd": startAssistantDir(), "text": "hello"}
	maps.Copy(params, more)
	id := startAssistantReplyOf(n.t, n.call("assistant.send", params)).SessionID
	n.until("the first turn to be started", func() bool { return len(c.got("turn/start")) == 1 })
	return id
}

// stored is the record of a session the node last had the manager save.
func (n *testNode) stored(id string) map[string]any {
	n.t.Helper()
	puts := n.events("state.put")
	for i := len(puts) - 1; i >= 0; i-- {
		var put struct {
			SessionID string         `json:"session_id"`
			State     map[string]any `json:"state"`
		}
		if json.Unmarshal([]byte(puts[i]), &put) == nil && put.SessionID == id {
			return put.State
		}
	}
	return nil
}

func (n *testNode) untilStored(what, id string, want func(state map[string]any) bool) {
	n.t.Helper()
	n.until(what, func() bool { return want(n.stored(id)) })
}

// writeRollout writes the log Codex keeps of a thread in one of its homes, and returns its path.
func writeRollout(t *testing.T, home, thread, dir string) string {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	path := filepath.Join(home, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"), "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"timestamp": at.Format(time.RFC3339Nano), "type": "session_meta",
		"payload": map[string]any{"id": thread, "cwd": dir, "originator": "codex_cli_rs", "source": "vscode", "timestamp": at.Format(time.RFC3339Nano)}})
	if err := os.WriteFile(path, append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
