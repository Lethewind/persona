package node

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// A Claude session already open in another client — Claude's desktop app, a terminal Persona does not drive — is not
// resumed from the phone: a second `claude --resume` would write the same transcript as the one running. Without a
// terminal host Persona cannot see those as live (they list as not running), so the check is on the session files
// every running claude writes (sessions/<pid>.json in its config directory).

// Refusals of a start or resume, with nothing started or typed (the app shows the reason): a running claude has the
// session open; the machine's engine (herdr) is not running or not installed.
const (
	openElsewhere = "open_elsewhere"
	engineMissing = "engine_missing"
)

// claudeOpenElsewhere is the running claude that has session id open, outside any pane Persona drives (callers ask
// for sessions with no live agent), and where it runs (whereOpen).
func (n *Node) claudeOpenElsewhere(id string) (pid int, where string, ok bool) {
	return n.claudeOpenElsewhereExcept(id)
}

// claudeOpenElsewhereExcept is claudeOpenElsewhere while ignoring the node-owned process identities in
// excludePids: the warm compaction heal passes its own live process group leader (the tracked *exec.Cmd pid).
// A sessions/<pid>.json written by that process itself — or by a shell wrapper's child Claude Code in the same
// process group (Claude launches with osproc.GroupAttr/Setpgid) — is the node's own lock file, not a Claude
// opened in another client, and must not skip the heal (#24951). A live record for the same session id whose
// pid is outside those owned identities (a desktop app, a terminal Persona does not drive) still reports open
// elsewhere, so the warm block keeps its kill guard. The post-stop guard inside healClaudeContextOverflowTranscript
// still calls the unfiltered claudeOpenElsewhere after the owned pid is reaped, as defense in depth.
func (n *Node) claudeOpenElsewhereExcept(id string, excludePids ...int) (pid int, where string, ok bool) {
	if id == "" {
		return 0, "", false
	}
	owned := make(map[int]struct{}, len(excludePids))
	for _, exclude := range excludePids {
		if exclude > 0 {
			owned[exclude] = struct{}{}
		}
	}
	for _, c := range n.liveClaudes() {
		if c.SessionID != id {
			continue
		}
		if claudeSessionPidOwned(c.pid, owned) {
			continue // the node's own warm process tree wrote this session record
		}
		return c.pid, whereOpen(c.Entrypoint), true
	}
	return 0, "", false
}

// warmAssistantOwnedPids returns the process identities the warm compaction path owns and may stop: the launched
// process group leader behind p.cmd. Records written by wrapper children are matched to this leader by process
// group in claudeSessionPidOwned. Bare test procs with no command yield none.
func warmAssistantOwnedPids(p *assistantProc) []int {
	if p != nil && p.cmd != nil && p.cmd.Process != nil {
		return []int{p.cmd.Process.Pid}
	}
	return nil
}

// claudeProc is a running claude's sessions/<pid>.json: the session it has open and how it runs it.
type claudeProc struct {
	pid        int
	SessionID  string `json:"sessionId"`
	Entrypoint string `json:"entrypoint"`
	Cwd        string `json:"cwd"`
	Name       string `json:"name"`
	// NameSource says where Name came from: "derived" is the one Claude Code makes up itself, its directory's base
	// name and two hex digits ("home-a8"); "user", "peer", "collision", "auto" and "hook" are names something chose.
	NameSource string `json:"nameSource"`
	// Kind is "interactive" for a claude in a terminal, "bg" for a background session Claude's daemon runs; Status is
	// busy, idle, shell (idle with background commands running) or waiting (claudebg.go).
	Kind   string `json:"kind"`
	Status string `json:"status"`
	// StatusUpdatedAt is when Status was last written, in Unix milliseconds (0 from a Claude Code that writes none).
	StatusUpdatedAt int64 `json:"statusUpdatedAt"`
	// ParkedJobID is set while an interactive claude has sent its own session to the background (claudebg.go).
	ParkedJobID string `json:"parkedJobId"`
	JobID       string `json:"jobId"` // a background session's job (claudebg.go)
	Spare       bool   `json:"spare"` // a warm background process no session has claimed yet
	StartedAt   int64  `json:"startedAt"`
	// ProcStart is when that process started, as Claude Code writes it (on Linux the starttime of /proc/<pid>/stat): a
	// file left by a claude that exited names a pid that may belong to another program by now.
	ProcStart string `json:"procStart"`
	// The claude's peer inbox (claudepeer.go): where it listens and the protocol it speaks.
	MessagingSocketPath string `json:"messagingSocketPath"`
	PeerProtocol        int    `json:"peerProtocol"`
	// Tmux is the pane Claude Code says it runs in ("orc:@11.%11", its session:window.pane), "" for one that is not in
	// tmux: the approval in such a pane can be answered from the app (#2562).
	Tmux string `json:"tmux"`
	dir  string // the sessions directory the file is in (its key file is next to it)
}

// literalGlobPath quotes every glob metacharacter in a literal directory. Windows does not support backslash escaping
// in filepath patterns, so use character classes there. The caller appends the active *.json suffix separately.
func literalGlobPath(path string) string {
	return literalGlobPathForOS(path, runtime.GOOS)
}

func literalGlobPathForOS(path, goos string) string {
	if goos == "windows" {
		return windowsGlobEscapes.Replace(path)
	}
	return globEscapes.Replace(path)
}

// Made once: a Replacer builds its table anew each time it is made (#2826's allocation bound).
var (
	windowsGlobEscapes = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]")
	globEscapes        = strings.NewReplacer(`\`, `\\`, "[", `\[`, "*", `\*`, "?", `\?`)
)

// runningPIDsFrom is how many sessions/<pid>.json make liveClaudes read the running pids first: about where a read of
// /proc (0.9 ms with 450 processes) costs what checking that many files one by one does.
var runningPIDsFrom = 200 // a variable so tests can take the list for a few files

// liveClaudes reads the sessions/<pid>.json of every claude still running, in every config directory, once per pid.
// The list calls it on every rebuild (once a second): a directory is listed again only once it changed, and a file is
// read again only once it changed (claudefiles.go). Most files there are left by claudes that exited; on Linux those
// whose pid no process has are passed over by name (runningPIDs), so a pass costs what the running claudes cost.
func (n *Node) liveClaudes() []claudeProc {
	return n.liveClaudesInDirs(n.existingClaudeDirs())
}

func (n *Node) liveClaudesInDirs(configDirs []string) []claudeProc {
	n.liveClaudeScans.Add(1)
	var out []claudeProc
	seen := map[int]bool{}
	var dirs []string
	for _, dir := range configDirs {
		dirs = append(dirs, filepath.Join(dir, "sessions"))
	}
	names := make([][]string, len(dirs))
	files := 0
	for i, sessions := range dirs {
		names[i] = n.cfiles.jsonNames(sessions)
		files += len(names[i])
	}
	// Read after the directories: a file listed above was written by a process already started then, so this has its pid
	// for as long as it runs. nil where processes are not listed this way, and for a few files, which cost less checked
	// one by one than a read of /proc: every file is checked as before.
	var running map[int]bool
	if files >= runningPIDsFrom {
		running = runningPIDs()
	}
	listed := map[string]bool{}
	for i, sessions := range dirs {
		for _, name := range names[i] {
			p, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
			if err != nil || p <= 0 || seen[p] {
				continue
			}
			if running != nil && !running[p] {
				continue // no process has that pid: a claude that exited left it (sameProcess would say so)
			}
			f := filepath.Join(sessions, name)
			st, err := os.Stat(f)
			if err != nil || st.Size() > claudeFileMaxBytes {
				continue
			}
			listed[f] = true
			c, ok := n.cfiles.parse(f, st)
			if !ok {
				continue
			}
			c.pid, c.dir = p, sessions
			if !sameProcess(p, claudeFileStart(c.ProcStart)) {
				continue // a file left by a claude that exited (its pid may have been reused)
			}
			seen[p] = true
			out = append(out, c)
		}
	}
	n.cfiles.keep(dirs, listed)
	return out
}

// liveClaudesIn returns liveClaudes() at most once per list pass when pass is non-nil.
func (n *Node) liveClaudesIn(pass *codexListPass) []claudeProc {
	if pass == nil {
		return n.liveClaudes()
	}
	if !pass.liveClaudesSet {
		pass.liveClaudes = n.liveClaudesInDirs(n.existingClaudeDirsIn(pass))
		pass.liveClaudesSet = true
	}
	return pass.liveClaudes
}

// liveClaudeByIDIn looks up session id in the pass's cached liveClaudes() scan, indexing by session id on first lookup.
func (n *Node) liveClaudeByIDIn(id string, pass *codexListPass) (claudeProc, bool) {
	if pass == nil {
		for _, c := range n.liveClaudes() {
			if c.SessionID == id {
				return c, true
			}
		}
		return claudeProc{}, false
	}
	live := n.liveClaudesIn(pass)
	if pass.liveClaudeByID == nil && len(live) > 0 {
		pass.liveClaudeByID = make(map[string]claudeProc, len(live))
		for _, c := range live {
			if _, exists := pass.liveClaudeByID[c.SessionID]; !exists {
				pass.liveClaudeByID[c.SessionID] = c
			}
		}
	}
	c, ok := pass.liveClaudeByID[id]
	return c, ok
}

// liveClaudeForPID locates and verifies a single live Claude process's sessions/<pid>.json,
// checking pid's own CLAUDE_CONFIG_DIR first (so alias/wrapper launchers with custom config
// directories or non-claude binary names work immediately without waiting for the 30s scan),
// then known config directories and the default directory.
func (n *Node) liveClaudeForPID(pid int) (claudeProc, bool) {
	if pid <= 0 {
		return claudeProc{}, false
	}
	// A process in a child Linux PID namespace writes sessions/<inner-pid>.json using its container PID,
	// never sessions/<host-pid>.json. Checking only the inner PID avoids reading a stale host-PID file.
	filePID := pid
	if inner := procInnerNSPID(pid); inner > 0 {
		filePID = inner
	}
	var dirs []string
	if n.sessionScope != nil {
		dirs = []string{n.sessionScope.claude}
	} else {
		if dir := n.procConfigDirOf(pid); dir != "" {
			dirs = append(dirs, dir)
		}
		dirs = append(dirs, n.existingClaudeDirs()...)
		if def := n.defaultClaudeDir(); def != "" {
			dirs = append(dirs, def)
		}
	}
	seen := map[string]bool{}
	name := filepath.Join("sessions", strconv.Itoa(filePID)+".json")
	for _, dir := range dirs {
		f := n.claudeSessionFileIn(dir, name)
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		st, err := os.Stat(f)
		if err != nil || st.Size() > claudeFileMaxBytes {
			continue
		}
		c, ok := n.cfiles.parse(f, st)
		if !ok || c.Spare || c.SessionID == "" {
			continue
		}
		c.pid, c.dir = pid, filepath.Dir(f)
		if !sameProcess(pid, claudeFileStart(c.ProcStart)) {
			continue
		}
		return c, true
	}
	return claudeProc{}, false
}

// Where a claude outside Persona's panes has a session open: the open_elsewhere refusal's `where`, which the hub says
// in the app's language (apierr openElsewhereKeys, rpc-errors.open_elsewhere_*), and its words here.
const (
	whereDesktop    = "desktop"
	whereTerminal   = "terminal"
	whereProgram    = "program"
	whereOther      = "other"
	whereAgentsList = "agents_list" // a parked session's pane on Claude Code's agents list (claudebg.go)
)

var whereNames = map[string]string{
	whereDesktop:  "Claude 桌面版",
	whereTerminal: "电脑上的一个终端",
	whereProgram:  "电脑上的另一个程序",
	whereOther:    "电脑上的另一个地方",
}

// whereOpen is where a claude runs, from its entrypoint. The desktop app writes "claude-desktop" and, in some builds,
// a suffix ("claude-desktop-3p"); all of them are the desktop app.
func whereOpen(entrypoint string) string {
	switch {
	case desktopEntrypoint(entrypoint):
		return whereDesktop
	case entrypoint == "cli":
		return whereTerminal
	case strings.HasPrefix(entrypoint, "sdk"):
		return whereProgram
	default:
		return whereOther
	}
}

// desktopEntrypoint: the claude runs in Claude's desktop app.
func desktopEntrypoint(entrypoint string) bool {
	return strings.HasPrefix(entrypoint, "claude-desktop")
}

// openElsewhereRefusal is the refusal for a resume of a session open in another client, nil when none has it open,
// passing over the processes in excludePids (claudeOpenElsewhereExcept). Its words name no device.
func (n *Node) openElsewhereRefusal(id string, excludePids ...int) error {
	pid, where, ok := n.claudeOpenElsewhereExcept(id, excludePids...)
	if !ok {
		return nil
	}
	w := whereNames[where]
	if w != "" && w[0] < 0x80 {
		w = " " + w // "in the Claude desktop app" in Chinese: a space between Chinese and a Latin word
	}
	return refusal(openElsewhere, "这个会话正在"+w+"里开着，Persona 不会再起一个 Claude 同时写它：在"+w+
		"里接着用，或者先在那边关掉它再发。这次没有发送。", map[string]any{"pid": pid, "where": where})
}
