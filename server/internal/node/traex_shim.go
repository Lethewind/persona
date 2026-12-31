package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/traex"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Codex-compatible CLI can run in herdr panes without being recognized by the host. The node therefore finds
// it itself in every host's panes:
//   - foreground client arguments (`traex resume <id>`, `traecli resume <id>`, `--resume <id>`) explicitly name
//     the conversation opened in that terminal and take precedence over shared writer metadata;
//   - <CLI data>/thread-writer-locks/<thread id>.owner.json names the pid writing each thread (session); a dedicated
//     per-terminal writer's environment holds the host's pane variable (host.PaneEnv: HERDR_PANE_ID / HC_TERMINAL_ID),
//     whereas a shared app-server writer can own conversations across multiple terminals while retaining only its
//     launching terminal's environment, so shared writers never bind unrelated conversations to a terminal;
//   - its conversation is paginated SQLite history (state_<n>.sqlite + thread_history_<n>.sqlite) or a legacy rollout
//     under <CLI data>/sessions/YYYY/MM/DD (transcript/codex.go);
//   - native host lifecycle reports (Working/Done/Blocked/Idle) are preserved; when the host reports none (or only the
//     synthetic classic-herdr resume fallback), a spinner in the terminal title or "esc to interrupt" on screen is
//     working, a numbered choice on screen is blocked, and anything else is a finished turn.

// The TRAE protocol/status/pane-selection core lives in agentexec/codex/traex;
// this file binds the node's process, host, cache and launcher adapters.

func (n *Node) traexHome() string {
	return traex.HomeDir(n.home, n.dir, n.sessionScope != nil)
}

func (n *Node) traexPath(id string) string { return n.traexPathIn(id, nil) }

// traexPathIn is traexPath sharing the list pass's paginated snapshot, existence cache, and missLook.
func (n *Node) traexPathIn(id string, pass *rolloutRound) string {
	if _, ok := n.traexThreadIn(id, pass); ok {
		p := n.codexAppHistoryFile(codexSource{home: n.traexHome(), thread: id})
		if transcriptFileExistsIn(p, pass.files()) {
			return p
		}
	}
	return rolloutPathIn(n.traexHome(), id, pass)
}

func (n *Node) traexTitle(id string) string {
	if t, ok := n.traexThread(id); ok && t.Title != "" {
		return t.Title
	}
	return threadTitle(n.traexHome(), id)
}

var traexCache = struct {
	sync.Mutex
	panes  map[int]string // pid → its pane, a stored PaneRef (from its environment; a pid never moves)
	status map[string]traexState
}{panes: map[int]string{}, status: map[string]traexState{}}

type traexState struct {
	status string
	at     time.Time
}

func traexThreadMap(threads map[string]appdb.Thread) map[string]traex.Thread {
	out := make(map[string]traex.Thread, len(threads))
	for id, t := range threads {
		out[id] = traex.Thread{ID: t.ID, Source: t.Source, Cwd: t.Cwd}
	}
	return out
}

func (n *Node) traexOwnerDeps() traex.OwnerDeps {
	home := n.traexHome()
	return traex.OwnerDeps{
		Home:        home,
		Alive:       alive,
		ProcessArgv: func(pid int) ([]string, error) { return processArgv(pid) },
		RolloutPath: rolloutPath,
		MetaOf: func(h, p string) traex.Meta {
			m := metaOf(h, p)
			return traex.Meta{Root: m.root, Cwd: m.cwd, Sub: m.sub}
		},
		Paginated: codexhistory.HistoryDBPath(home, codexNumberedDBGlob) != "",
	}
}

// paneOfPID reads the pane a process runs in from its environment (Linux: /proc; macOS: ps -E): the variable of the
// first host whose PaneEnv it holds, as a stored PaneRef. Cached per pid.
func (n *Node) paneOfPID(pid int) string {
	traexCache.Lock()
	p, ok := traexCache.panes[pid]
	traexCache.Unlock()
	if ok {
		return p
	}
	if len(n.hosts.All()) == 0 {
		return "" // nothing to look for; not cached, the pid's pane is not known to be none
	}
	var env []byte
	if runtime.GOOS == "linux" {
		env, _ = os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		env, _ = exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
		cancel()
	}
	for _, h := range n.hosts.All() {
		if m := traex.PaneEnvRe(h.PaneEnv()).FindSubmatch(env); m != nil {
			p = host.PaneRef{Kind: h.Kind(), ID: string(m[1])}.String()
			if h.Kind() == host.Herdr { // which server's pane: a named session's is qualified (#2196)
				picked := pickedEnv(string(env))
				p = n.envPane(func(name string) string { return picked[name] })
			}
			break
		}
	}
	traexCache.Lock()
	traexCache.panes[pid] = p
	traexCache.Unlock()
	return p
}

// traexSnapshotAgents turns the panes running a compatible CLI into agents. The decision core lives in
// agentexec/codex/traex; this wrapper binds the node's thread, owner, pane and status ports.
func (n *Node) traexSnapshotAgents(ctx context.Context, panes []host.Agent, agents []host.Agent) []host.Agent {
	threads := traexThreadMap(n.traexThreads())
	owners := traex.ReadOwners(n.traexOwnerDeps(), threads)
	paneByPID := make(map[int]string, len(owners.Direct)+len(owners.Shared))
	for pid := range owners.Direct {
		paneByPID[pid] = n.paneOfPID(pid)
	}
	for pid := range owners.Shared {
		paneByPID[pid] = n.paneOfPID(pid)
	}
	var paneProcs func(context.Context, string) ([]int, error)
	if n.hosts != nil {
		paneProcs = func(ctx context.Context, pane string) ([]int, error) {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return n.paneProcesses(pctx, pane)
		}
	}
	return traex.SnapshotAgents(ctx, n.traexHome(), threads, owners, paneByPID, panes, agents,
		parentPID,
		processArgv,
		paneProcs,
		func(name string) bool {
			return traex.IsLauncher(name, func(base string) bool {
				l, ok := n.managed.Launcher(base)
				return ok && l.AgentType() == traexAgent
			})
		},
		func(name string) bool { return shellProgram(name) || windowsPowerShellProgram(name) },
		func(home, id string) string {
			return metaOf(home, rolloutPath(home, id)).cwd
		},
		n.traexStatus,
	)
}

// traexStatus: working from the title's spinner at once; otherwise the screen, read at most every 2s.
func (n *Node) traexStatus(ctx context.Context, p host.Agent) string {
	if traex.TitleWorking(p.RawTitle) {
		return proto.StatusWorking // braille spinner: a turn is running
	}
	traexCache.Lock()
	s, ok := traexCache.status[p.PaneID]
	traexCache.Unlock()
	if ok && time.Since(s.at) < 2*time.Second {
		return s.status
	}
	var status string
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	text, err := n.readPane(rctx, p.PaneID, "visible", 40)
	cancel()
	if err != nil {
		status = s.status // keep the last known
		if status == "" {
			status = proto.StatusUnknown
		}
	} else {
		status = traex.ScreenStatus(text)
	}
	traexCache.Lock()
	traexCache.status[p.PaneID] = traexState{status, time.Now()}
	traexCache.Unlock()
	return status
}
