package t3code

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentexec/t3code/status"
	"github.com/nwverse/persona/server/internal/agentexec/t3code/visit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The T3 Code engine (docs/integrations/engines.md "T3 Code"). T3 Code (github.com/pingdotgg/t3code) runs coding agents
// (Codex, Claude Code and others) in threads its local server owns; its desktop, web and phone clients all talk to that
// server. While the machine's engine is T3 Code, the node runs an in-process runtime bridge (runtimes.go) to it:
//
//   - It finds the server by the runtime state file the server writes (<T3 home>/userdata/server-runtime.json, the T3
//     home being $T3CODE_HOME or ~/.t3), which names its loopback origin, pid and version.
//   - It reads threads and their timelines through the server's MCP endpoint (/mcp, the tools outside agents use:
//     t3_project_list, t3_thread_list, t3_thread_read, t3_thread_interrupt), signed in with a session it issues itself
//     on this machine with the t3 command line (`t3 auth session issue`), kept in memory and revoked when the bridge
//     stops.
//   - It starts threads and sends messages with `t3 thread start` and `t3 thread send`, the command line T3 Code
//     documents for scripts on the host. These run with the machine owner's authority, as T3 Code's own clients do, so
//     a thread in any mode takes them. A session issued with `t3 auth session issue` carries T3 Code's narrowest mode
//     ceiling (approval-required), which would refuse sends to threads in the default full-access mode. A mid-turn
//     interjection (`steer: true` on a busy thread, text only) instead calls MCP `t3_thread_send` with `mode: "steer"`
//     through actOnThread (signing in a temporary full-access session above approval-required and revoking it after),
//     falling back to `t3 thread send` only on explicit pre-dispatch refusals.
//   - A start with no first message opens a session that waits for one: that message starts the thread, which goes on
//     under the same session id (t3codebridge_waiting.go).
//   - A new thread runs with the provider and model the bridge picks from the start's launcher and model and what T3
//     Code offers, not only T3 Code's default model, which may be unset (t3codebridge_models.go); with that default's
//     options when it runs its provider and model, read from the server's settings file beside its state for the
//     default for all projects; and with the thinking effort and permission mode the start picked, never in a broader
//     mode (t3codebridge_modes.go).
//   - A new thread is titled from what its first message says, not from the context blocks it may open with, and T3
//     Code is asked to name it with its own title model; a rename in Persona renames the thread in T3 Code
//     (t3codebridge_titles.go). T3 Code's titles reach Persona with its thread list.
//   - A message with pictures goes through T3 Code's MCP attachment tools instead, sent with a full-access session the
//     bridge signs in for that message and revokes after (t3codebridge_pictures.go).
//
//   - It reads what a live thread waits on, so a thread that asks shows as Needs you, and raises its questions as cards.
//     A card's answer, and a stop, in a thread above the ceiling of the bridge's session go with a full-access session
//     signed in for that answer or stop and revoked after (t3codebridge_questions.go).
//   - It lists each thread's queued messages, held ones included, on its row, and sends them now from the phone: a
//     running turn is interrupted without stop, a held queue is taken out and sent again in order (t3codebridge_queue.go).
//   - A thread seen in Persona is visited in T3 Code, on the server's RPC socket as its own clients do, so it is not
//     Done there either (node/t3codevisit).
//   - A thread on a Claude provider runs Claude Code through its SDK, so its conversation is a Claude transcript on this
//     machine: its row names that transcript, read from the server's state database beside its state, so the thread is
//     listed once and a message to the transcript goes to the thread (t3codebridge_transcripts.go). Once no run is
//     live, the row also names the background work T3 Code still holds, so a background command Stop ended is not
//     shown running for ever (#31310). A thread on a Codex provider names its Codex thread the same way
//     (codex_thread), so it is not listed again as Codex history.
//   - A finished thread that was read in T3 Code since its latest run ended is listed idle, not done, so it is not
//     Unread in Persona: T3 Code's read watermark of each thread is read from the same database (node/t3codestatus).
//
// What T3 Code does not let the bridge do stays in T3 Code: approvals (its MCP tools cannot answer one), rewinds,
// worktree management and changing a running thread's mode or effort.

// RuntimeID is the runtime id the T3 Code bridge registers with (and its sessions' space kind and host).
const RuntimeID = proto.EngineT3Code

var (
	// PollInterval is how often the bridge refreshes T3 Code's threads.
	PollInterval = 2 * time.Second
	// RestartInterval is the wait before the bridge looks for the server again after its loop ends.
	RestartInterval = 3 * time.Second
	// SessionTTL is how long a session the bridge issues lasts when the bridge never revokes it (the node died).
	SessionTTL = "7d"
	// ListMost is the most threads the bridge lists (newest first).
	ListMost = 300
	// ReadPages is the most timeline pages (of 100 items) one session.items reads.
	ReadPages = 20
)

// t3codeServerState is what the T3 server writes to server-runtime.json while it runs (PersistedServerRuntimeState).
type t3codeServerState struct {
	Version       int    `json:"version"`
	PID           int    `json:"pid"`
	Port          int    `json:"port"`
	Origin        string `json:"origin"`
	ServerVersion string `json:"serverVersion"`

	mcpEndpoint string // the MCP endpoint built from the parsed, checked origin; set by t3codeServerOf
	settings    string // the server's settings file, beside its state (t3codeAllProjectsDefault); set by t3codeServerOf
	stateDB     string // the server's state database, beside its state (t3codeClaudeSessions); set by t3codeServerOf
}

// t3codeHome is the T3 home: $T3CODE_HOME, else ~/.t3 (T3 Code's resolveBaseDir).
func t3codeHome() string {
	if v := strings.TrimSpace(os.Getenv("T3CODE_HOME")); v != "" {
		return proto.ExpandHome(v, userHome())
	}
	h := userHome()
	if h != "" {
		return filepath.Join(h, ".t3")
	}
	return ""
}

// t3codeServerOf reads the running server's state under home: the packaged server's (userdata) first, then a
// development server's (dev). ok only for a state that names a loopback http origin and a process that is alive.
func t3codeServerOf(home string) (t3codeServerState, bool) {
	if home == "" {
		return t3codeServerState{}, false
	}
	for _, dir := range []string{"userdata", "dev"} {
		raw, err := os.ReadFile(filepath.Join(home, dir, "server-runtime.json"))
		if err != nil {
			continue
		}
		var st t3codeServerState
		if json.Unmarshal(raw, &st) != nil || st.PID <= 0 {
			continue
		}
		endpoint, ok := t3codeMCPEndpoint(st.Origin)
		if !ok {
			continue
		}
		st.mcpEndpoint = endpoint
		st.settings = filepath.Join(home, dir, "settings.json")
		st.stateDB = filepath.Join(home, dir, StateDB)
		if !Alive(st.PID) {
			continue
		}
		return st, true
	}
	return t3codeServerState{}, false
}

// Alive reports whether the server's process is running; tests replace it.
var Alive = osproc.Alive

// t3codeMCPEndpoint is the MCP endpoint of origin when origin is a plain http origin on this computer (127.0.0.1, ::1
// or localhost): ok is false otherwise. The bridge sends the session it issued only there, so the origin is parsed the
// way the HTTP client will read it, and anything that could move the request elsewhere or hide where it goes (user
// info, a path, a query, a fragment, an opaque form) is refused. The endpoint is built from the parsed host, never by
// joining raw strings.
func t3codeMCPEndpoint(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", false
	}
	return (&url.URL{Scheme: "http", Host: u.Host, Path: "/mcp"}).String(), true
}

// Bin is the t3 command line: on PATH, else the launcher the desktop app writes in the T3 home (bin/t3), else
// the one `t3 install` puts in ~/.local/bin. "" when there is none. Tests replace it.
var Bin = func() string {
	name := "t3"
	if runtime.GOOS == "windows" {
		name = "t3.cmd"
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	var cands []string
	if home := t3codeHome(); home != "" {
		cands = append(cands, filepath.Join(home, "bin", name))
	}
	if home := userHome(); home != "" {
		cands = append(cands, filepath.Join(home, ".local", "bin", name))
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

// Run runs the t3 command line with args (stdin when not ""), and answers its standard output. A failure carries
// the first line of its standard error, which is how the t3 command line reports an expected failure. Tests replace it.
var Run = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	bin := Bin()
	if bin == "" {
		return nil, errT3CodeNoCLI
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, fmt.Errorf("t3 %s: %s", args[0], strings.TrimSpace(line))
		}
		return nil, fmt.Errorf("t3 %s: %w", args[0], err)
	}
	return out, nil
}

var errT3CodeNoCLI = errors.New("这台电脑上找不到 t3 命令行")

// t3codeBridge bridges T3 Code's server to the node's runtime protocol.
type t3codeBridge struct {
	mcp  *t3codeMCP
	conn net.Conn
	peer *rpc.Peer
	logf func(string, ...any)
	wake chan struct{} // a refresh now (after a change Persona made)
	// seen tells T3 Code which threads were seen in Persona (session.seen); set by runT3CodeBridge.
	seen *t3codevisit.Visitor
	// settings is the server's settings file, where T3 Code keeps its default model for all projects
	// (t3codeAllProjectsDefault); "" when not known.
	settings string
	// stateDB is the server's state database, where T3 Code keeps the Claude session or Codex thread each thread runs
	// (t3codeClaudeSessions); "" when not known. claude is what was read from it, used by refresh only.
	stateDB string
	claude  t3codeClaudeRead
	visits  t3codestatus.Visits // which threads were read in T3 Code since their latest run ended, used by refresh only
	// namesAtLaunch: T3 Code names a thread from its first message when its launch asks it to (t3_thread_launch's
	// generateTitle, `t3 thread start --generate-title`, T3 Code 0.1.12 and later); read from tools/list when the bridge
	// starts. Without it a thread is asked to name itself once launched (t3codebridge_titles.go).
	namesAtLaunch bool

	mu       sync.Mutex
	threadOf map[string]string             // Persona session_id -> T3 thread id
	projects map[string]t3codeProject      // T3 project id -> project
	threads  map[string]t3codeThreadListed // T3 thread id -> last listed
	asks     map[string]*t3codeAsk         // "<thread id>/<request id>" -> a question's card (t3codebridge_questions.go)
	waiting  map[string]*t3codeWaiting     // Persona session_id -> a start with no first message (t3codebridge_waiting.go)
	efforts  map[string]*t3codeEffort      // T3 thread id -> the thinking effort Persona started it with (t3codebridge_modes.go)
	queues   map[string]t3codeQueueSeen    // T3 thread id -> its queued messages as last read (t3codebridge_queue.go)
	pushed   string                        // last marshalled sessions list
	// waitFile keeps the started waiting sessions across a restart of the bridge or the node (t3code-waiting.json
	// beside the runtime socket; "" keeps none). keepMu orders its writes and guards kept, what was last written or read,
	// and keepFailing, that the last write failed (logged once until one goes through).
	waitFile    string
	keepMu      sync.Mutex
	kept        string
	keepFailing bool

	// fullAccessDownUntil: a full-access sign-in for an answer failed, and until then the questions of threads above
	// the bridge's ceiling get no card (t3codebridge_questions.go). Guarded by mu.
	fullAccessDownUntil time.Time

	firstMu     sync.Mutex             // one first message to a waiting session at a time (t3codebridge_waiting.go)
	threadLocks map[string]*sync.Mutex // per-thread lock for sendNow / send / interrupt ordering (t3codebridge_queue.go)
}

// t3codeProject is a project as t3_project_list answers it (the fields the bridge reads).
type t3codeProject struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	WorkspaceRoot string `json:"workspaceRoot"`
	// DefaultModelSelection is the model a thread started in it runs with when its start names none; nil when the
	// project has none (t3codebridge_models.go).
	DefaultModelSelection *t3codeModelSelection `json:"defaultModelSelection"`
}

// t3codeThreadListed is a thread as t3_thread_list answers it (OrchestratorMcpThreadListItem, the fields the bridge
// reads).
type t3codeThreadListed struct {
	ThreadID           string `json:"threadId"`
	ProjectID          string `json:"projectId"`
	Title              string `json:"title"`
	Status             string `json:"status"`
	ProviderInstanceID string `json:"providerInstanceId"`
	Model              string `json:"model"`
	RuntimeMode        string `json:"runtimeMode"`
	InteractionMode    string `json:"interactionMode"`
	ParentThreadID     string `json:"parentThreadId"`
	LatestRunID        string `json:"latestRunId"`
	ItemCount          int    `json:"itemCount"`
	Settled            bool   `json:"settled"`
	UpdatedAt          string `json:"updatedAt"`
	// PendingBackgroundTasks is the background work T3 Code still holds for the thread (its provider's task ids); nil
	// from a server that does not list it (t3codebridge_transcripts.go, "Background work T3 Code ended").
	PendingBackgroundTasks *[]t3codePendingTask `json:"pendingBackgroundTasks"`

	// pending is how many approvals and questions the thread waits on (its read's pendingRequestCount), read for live
	// threads only; nil when not read or from a server that does not count them.
	pending *int
	// effort is the thinking effort Persona started the thread with, which T3 Code does not list; "" when not known.
	effort string
	// read is whether the thread was read in T3 Code since its latest run ended (b.visits), set by refresh.
	read bool
}

func newT3CodeBridge(mcp *t3codeMCP, conn net.Conn, logf func(string, ...any)) *t3codeBridge {
	return &t3codeBridge{
		mcp:         mcp,
		conn:        conn,
		logf:        logf,
		wake:        make(chan struct{}, 1),
		threadOf:    map[string]string{},
		projects:    map[string]t3codeProject{},
		threads:     map[string]t3codeThreadListed{},
		asks:        map[string]*t3codeAsk{},
		waiting:     map[string]*t3codeWaiting{},
		efforts:     map[string]*t3codeEffort{},
		queues:      map[string]t3codeQueueSeen{},
		threadLocks: map[string]*sync.Mutex{},
	}
}

func (b *t3codeBridge) run(ctx context.Context, version string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer b.conn.Close()
	defer b.mcp.close()
	if err := b.mcp.initialize(ctx); err != nil {
		return err
	}
	b.namesAtLaunch = b.mcp.toolTakes(ctx, "t3_thread_launch", "generateTitle")
	b.peer = rpc.New("t", b.conn)
	b.peer.OnRequest = b.request
	served := make(chan error, 1)
	go func() { served <- b.peer.Serve(ctx, b.conn) }()

	hello := agentjson.Object{
		"runtime":  RuntimeID,
		"name":     proto.EngineNames[proto.EngineT3Code],
		"agent":    "codex",
		"version":  version,
		"instance": agentutil.NewUUID(),
		"caps": agentjson.Object{"check_idle": true, "send": true, "steer": true, "interrupt": true, "start": true, "close": true, "rename": true,
			"queue_send_now": true,  // its threads' queued messages, sent now (t3codebridge_queue.go)
			"seen":           true}, // it keeps a read mark of its own, moved when a thread is seen in Persona
	}
	if err := b.peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		return fmt.Errorf("hello: %w", err)
	}

	t := time.NewTicker(PollInterval)
	defer t.Stop()
	for {
		if err := b.refresh(ctx); err != nil {
			return err
		}
		select {
		case err := <-served:
			if err == nil {
				err = errors.New("the runtime host closed the connection")
			}
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-b.wake:
		}
	}
}

// refresh lists T3 Code's projects and threads, with what the live ones wait on, pushes them as sessions when they
// changed, and keeps the cards of their questions up to date.
func (b *t3codeBridge) refresh(ctx context.Context) error {
	projects, err := b.listProjects(ctx)
	if err != nil {
		return err
	}
	threads, complete, err := b.listThreads(ctx)
	if err != nil {
		return err
	}
	b.readPending(ctx, threads)
	b.readQueues(ctx, threads)
	claude := b.claudeSessions(ctx, threads)
	runs, statuses := make([]string, len(threads)), make([]string, len(threads))
	for i, th := range threads {
		runs[i], statuses[i] = th.LatestRunID, th.Status
	}
	b.visits.Refresh(ctx, runs, statuses, b.stateRows, b.logf)
	defer b.syncQuestions(ctx, threads)
	threadOf := map[string]string{}
	byID := map[string]t3codeThreadListed{}
	out := make([]agentjson.Object, 0, len(threads))
	b.mu.Lock()
	opened := b.openedLocked()
	for _, th := range threads {
		if e := b.efforts[th.ThreadID]; e != nil {
			th.effort, e.listed = e.level, true
		}
		th.read = b.visits.Read(th.LatestRunID)
		row, sid := mapT3CodeThread(th, projects[th.ProjectID])
		if sid == "" {
			continue
		}
		if c := claude[th.ThreadID]; c.session != "" { // its conversation is that Claude transcript (t3codebridge_transcripts.go)
			row["transcript"] = c.session
			if len(c.earlier) > 0 { // …and was the earlier ones' before (#26214)
				row["earlier_transcripts"] = c.earlier
			}
			if held, ok := t3codeBackgroundHeld(th); ok { // …whose background work T3 Code ended, Stop's included (#31310)
				row["background_held"] = held
			}
		} else if c.codex != "" { // …or that Codex thread (runtimecodex.go)
			row["codex_thread"] = c.codex
		}
		if q := b.queues[th.ThreadID].texts; len(q) > 0 { // T3 Code's queue: messages that wait for a turn (t3codebridge_queue.go)
			row["queued"] = q
		}
		if own := opened[th.ThreadID]; own != "" { // its first message went to a waiting session: it goes on under that id
			row["session_id"], sid = own, own
		}
		out = append(out, row)
		threadOf[sid] = th.ThreadID
		byID[th.ThreadID] = th
	}
	out = append(out, b.waitingRowsLocked(threadOf, byID, complete)...)
	for tid, e := range b.efforts {
		if _, ok := byID[tid]; !ok && e.listed && complete { // listed once and no more (archived, deleted)
			delete(b.efforts, tid)
		}
	}
	b.threadOf, b.projects, b.threads = threadOf, projects, byID
	b.mu.Unlock()
	b.keepWaiting() // a started thread no longer listed took its waiting session with it
	if raw, err := json.Marshal(out); err == nil && string(raw) != b.pushed {
		if b.peer.Notify("runtime.sessions", agentjson.Object{"sessions": out}) == nil {
			b.pushed = string(raw)
		}
	}
	return nil
}

// stateRows answers q, a read-only query of the state database, as sqlite3's JSON rows; q goes to sqlite3 on its input.
func (b *t3codeBridge) stateRows(ctx context.Context, q string) (rows json.RawMessage, err error) {
	if b.stateDB == "" {
		return nil, errors.New("T3 Code's state database is not known")
	}
	if _, err := os.Stat(b.stateDB); err != nil {
		return nil, err // a server that keeps none: no sqlite3 is started to find that out
	}
	err = readSQLiteJSON(ctx, b.stateDB, strings.NewReader(q), &rows)
	return rows, err
}

func (b *t3codeBridge) listProjects(ctx context.Context) (map[string]t3codeProject, error) {
	out := map[string]t3codeProject{}
	cursor := 0
	for page := 0; page < 20; page++ {
		var res struct {
			Projects   []t3codeProject `json:"projects"`
			NextCursor *int            `json:"nextCursor"`
		}
		if err := b.mcp.call(ctx, "t3_project_list", agentjson.Object{"cursor": cursor, "limit": 100}, &res); err != nil {
			return nil, err
		}
		for _, p := range res.Projects {
			out[p.ID] = p
		}
		if res.NextCursor == nil || *res.NextCursor <= cursor {
			break
		}
		cursor = *res.NextCursor
	}
	return out, nil
}

// listThreads lists T3 Code's threads, newest first, at most ListMost of them. complete says the list holds every
// thread: false when the cap, or a cursor that did not move on, cut it short, so a thread missing from it may still be there.
func (b *t3codeBridge) listThreads(ctx context.Context) ([]t3codeThreadListed, bool, error) {
	return b.scanThreads(ctx, false)
}

func (b *t3codeBridge) scanThreads(ctx context.Context, includeSubagents bool) (out []t3codeThreadListed, complete bool, err error) {
	cursor := 0
	for len(out) < ListMost {
		var res struct {
			Threads    []t3codeThreadListed `json:"threads"`
			NextCursor *int                 `json:"nextCursor"`
		}
		args := agentjson.Object{"allProjects": true, "includeSubagents": includeSubagents, "cursor": cursor, "limit": 100}
		if err := b.mcp.call(ctx, "t3_thread_list", args, &res); err != nil {
			return nil, false, err
		}
		if includeSubagents && res.Threads == nil {
			return nil, false, nil
		}
		out = append(out, res.Threads...)
		if res.NextCursor == nil {
			complete = true
			break
		}
		if *res.NextCursor <= cursor {
			break
		}
		cursor = *res.NextCursor
	}
	if len(out) > ListMost {
		out, complete = out[:ListMost], false
	}
	return out, complete, nil
}

// t3codeSessionID is the Persona session id of a T3 thread: "t3code-" and its id, "" when that is no valid id. A thread
// T3 Code launches for an MCP caller, every `t3 thread start` among them, has the id "mcp:" and a UUID, and ":" is not
// a session id's: each character a session id does not take becomes "_", and the first 8 hex digits of the id's
// SHA-256 follow, so two thread ids never share a session id ("t3code-mcp_<uuid>-<hash>").
func t3codeSessionID(threadID string) string {
	id := strings.TrimSpace(threadID)
	if id == "" {
		return ""
	}
	sid := "t3code-" + id
	if runtimeIDRe.MatchString(sid) {
		return sid
	}
	safe := strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && (r == '_' || r == '.' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '_'
	}, id)
	sum := sha256.Sum256([]byte(id))
	sid = "t3code-" + safe + "-" + hex.EncodeToString(sum[:4])
	if !runtimeIDRe.MatchString(sid) {
		return ""
	}
	return sid
}

// t3codeAgent is the Persona agent kind of a T3 provider instance: its default instances are named after their driver
// (codex, claudeAgent, cursor, opencode, pi…), and a custom one usually keeps the driver in its name.
func t3codeAgent(instance string) string {
	s := strings.ToLower(instance)
	switch {
	case strings.Contains(s, "claude"):
		return "claude"
	case strings.Contains(s, "codex"):
		return "codex"
	case strings.Contains(s, "opencode"):
		return "opencode"
	case strings.Contains(s, "gemini"):
		return "gemini"
	case strings.Contains(s, "antigravity"):
		return agyAgent
	case s == "pi" || strings.HasPrefix(s, "pi-") || strings.HasSuffix(s, "-pi"):
		return "pi"
	case strings.Contains(s, "cursor"):
		return "cursor"
	}
	return "codex" // T3 Code's default provider
}

// t3codeMode is the Persona permission mode of a thread's runtime and interaction modes (T3 Code's narrowest runtime
// mode asks before every change, as Claude Code's default does).
func t3codeMode(runtimeMode, interactionMode string) string {
	if interactionMode == "plan" {
		return "plan"
	}
	switch runtimeMode {
	case "approval-required":
		return "default"
	case "auto-accept-edits":
		return "acceptEdits"
	case "auto":
		return "auto"
	case "full-access":
		return proto.ModeBypass
	}
	return ""
}

func mapT3CodeThread(th t3codeThreadListed, p t3codeProject) (agentjson.Object, string) {
	sid := t3codeSessionID(th.ThreadID)
	if sid == "" {
		return nil, ""
	}
	cwd := strings.TrimSpace(p.WorkspaceRoot)
	title := agentutil.FirstNonEmpty(strings.TrimSpace(th.Title), strings.TrimSpace(p.Title), filepath.Base(cwd), "T3 Code")
	updated := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339Nano, th.UpdatedAt); err == nil {
		updated = t.UTC()
	}
	row := agentjson.Object{
		"session_id": sid,
		"title":      title,
		"cwd":        cwd,
		"status":     t3codestatus.Of(th.Status, th.ItemCount, th.pending, th.read),
		"updated_at": updated,
		"rev":        updated.UnixMilli(),
		"agent":      t3codeAgent(th.ProviderInstanceID),
	}
	if cwd != "" {
		row["space_id"] = cwd
		row["space_name"] = agentutil.FirstNonEmpty(strings.TrimSpace(p.Title), filepath.Base(cwd))
	}
	if m := strings.TrimSpace(th.Model); m != "" {
		row["model"] = m
	}
	if mode := t3codeMode(th.RuntimeMode, th.InteractionMode); mode != "" {
		row["permission_mode"] = mode
	}
	if th.effort != "" {
		row["effort"] = th.effort
	}
	if th.Settled { // settled in T3 Code (by its owner or by T3 Code) until its next turn: it asks nothing (#32482)
		row["asks_read"] = true
	}
	return row, sid
}

// Inspect subagents as well as the display threads. A held queue can
// survive a completed run, so require an explicit empty first page.
func (b *t3codeBridge) checkIdle(ctx context.Context) bool {
	if b.mcp == nil {
		return false
	}
	threads, complete, err := b.scanThreads(ctx, true)
	if err != nil || !complete {
		return false
	}
	seen := map[string]bool{}
	for _, th := range threads {
		if th.ThreadID == "" || seen[th.ThreadID] || ctx.Err() != nil {
			return false
		}
		// A completed foreground run may still own background tasks. An
		// older server that omits this field has not proved that they stopped.
		if th.PendingBackgroundTasks == nil || len(*th.PendingBackgroundTasks) != 0 {
			return false
		}
		seen[th.ThreadID] = true
		switch th.Status {
		case "idle", "completed", "interrupted", "cancelled", "failed", "rolled_back":
		default:
			return false
		}
		var page struct {
			Items []t3codeQueued `json:"items"`
			Next  *int           `json:"nextCursor"`
		}
		if err := b.mcp.call(ctx, "t3_queue", agentjson.Object{"action": "list", "threadId": th.ThreadID, "cursor": 0, "limit": 1}, &page); err != nil || page.Items == nil || len(page.Items) != 0 || page.Next != nil {
			return false
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.waiting {
		if w.thread.ThreadID != "" && !seen[w.thread.ThreadID] {
			return false
		}
	}
	return len(b.asks) == 0
}
