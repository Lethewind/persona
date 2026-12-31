package claude

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// This file holds the pure Claude process and mode-restart rules: CLI argument parsing, process classification,
// live-process candidate ranking and what became of a restart. The node looks the facts up and carries the restart out
// (sessionexec/switchflow/restart.go).

// LiveProc identifies a running Claude Code process for a session. Normally pid is its PID in
// the node's PID namespace (including after translating a container PID via Linux NSpid). When the terminal host runs in a
// sibling PID namespace whose processes are not visible in this node's /proc, pid is 0 and pane + panePID identify it
// through the terminal host's own pane.process_info, with argv from the host.
type LiveProc struct {
	pid     int
	start   string
	pane    string
	panePID int
	argv    []string
}

// NewLiveProc builds a LiveProc from its identity fields.
func NewLiveProc(pid int, start, pane string, panePID int, argv []string) LiveProc {
	return LiveProc{pid: pid, start: start, pane: pane, panePID: panePID, argv: argv}
}

// PID is the process PID in this node's PID namespace.
func (p LiveProc) PID() int { return p.pid }

// Start is the process start mark.
func (p LiveProc) Start() string { return p.start }

// Pane is the terminal pane the process lives in.
func (p LiveProc) Pane() string { return p.pane }

// PanePID is the process PID in the pane host's namespace.
func (p LiveProc) PanePID() int { return p.panePID }

// Argv is the process command line.
func (p LiveProc) Argv() []string { return p.argv }

// Known reports whether any process identity was found.
func (p LiveProc) Known() bool {
	return p.pid > 0 || (p.pane != "" && p.panePID > 0)
}

// ArgsHasPrintFlag reports whether a Claude CLI command line runs in non-interactive print mode (-p / --print)
// before "--" (for example `personad runner` running `claude -p`).
func ArgsHasPrintFlag(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		if argv[i] == "--" {
			return false
		}
		if argv[i] == "-p" || argv[i] == "--print" {
			return true
		}
	}
	return false
}

// ArgvSessionID extracts the explicit session UUID from --session-id / --resume / -r arguments before "--".
// Returns "" when none is present, the value is not a valid session ID, or --fork-session is set (a forked
// process runs a new session rather than the original ID).
func ArgvSessionID(argv []string, validID func(string) bool) string {
	if len(argv) < 2 {
		return ""
	}
	var sessionID, resumeID string
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if a == "--fork-session" || strings.HasPrefix(a, "--fork-session=") {
			return ""
		}
		switch {
		case a == "--session-id" && i+1 < len(argv):
			i++
			if validID(argv[i]) {
				sessionID = argv[i]
			}
		case strings.HasPrefix(a, "--session-id="):
			if v := strings.TrimPrefix(a, "--session-id="); validID(v) {
				sessionID = v
			}
		case (a == "--resume" || a == "-r") && i+1 < len(argv):
			i++
			if validID(argv[i]) {
				resumeID = argv[i]
			}
		case strings.HasPrefix(a, "--resume="):
			if v := strings.TrimPrefix(a, "--resume="); validID(v) {
				resumeID = v
			}
		case strings.HasPrefix(a, "-r="):
			if v := strings.TrimPrefix(a, "-r="); validID(v) {
				resumeID = v
			}
		}
	}
	return cmp.Or(resumeID, sessionID)
}

// RawHerdrProcessIsClaude classifies a raw host process entry as Claude Code from argv or the host process name.
func RawHerdrProcessIsClaude(p herdr.Process, isClaudeCmd func([]string) bool) bool {
	if len(p.Argv) > 0 {
		if isClaudeCmd(p.Argv) {
			return true
		}
	}
	if host.ClaudeVersionName(p.Name) {
		return true
	}
	started := p.Argv0
	if started == "" && len(p.Argv) > 0 {
		started = p.Argv[0]
	}
	return strings.Contains(strings.ToLower(p.Name), "claude") || strings.Contains(strings.ToLower(filepath.Base(started)), "claude")
}

// ArgvSession reports whether argv runs an interactive Claude Code, and the session it names ("" for none).
func ArgvSession(argv []string, validID func(string) bool) (id string, ok bool) {
	if !IsClaudeCmd(argv) || ArgsHasPrintFlag(argv) {
		return "", false
	}
	return ArgvSessionID(argv, validID), true
}

// RawSession is ArgvSession for a process as its terminal host reports it, which may be known by its name alone.
func RawSession(p herdr.Process, validID func(string) bool) (id string, ok bool) {
	if !RawHerdrProcessIsClaude(p, IsClaudeCmd) || ArgsHasPrintFlag(p.Argv) {
		return "", false
	}
	return ArgvSessionID(p.Argv, validID), true
}

// Descendants lists every process below roots, each once and none of the roots. parents maps a pid to its parent's.
func Descendants(parents map[int]int, roots []int) []int {
	children := make(map[int][]int, len(parents))
	for pid, ppid := range parents {
		if pid > 0 && ppid > 0 && ppid != pid {
			children[ppid] = append(children[ppid], pid)
		}
	}
	seen := make(map[int]bool, len(roots))
	var queue, out []int
	for _, r := range roots {
		if r > 0 && !seen[r] {
			seen[r] = true
			queue = append(queue, r)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, kid := range children[cur] {
			if !seen[kid] {
				seen[kid] = true
				out = append(out, kid)
				queue = append(queue, kid)
			}
		}
	}
	return out
}

// NamedPane labels a process with a pane its own environment names: want when it is one of them, never blindly.
func NamedPane(refs []string, want string) string {
	if len(refs) == 0 {
		return ""
	}
	if want != "" && slices.Contains(refs, want) {
		return want
	}
	return refs[0]
}

// LiveCandidate is one machine-wide scan match with its signal strength (lower is stronger).
type LiveCandidate struct {
	pid  int
	argv []string
	rank int // 0 verified session file, 1 argv flag, 2 open fd
}

// NewLiveCandidate is the process pid running argv, matched with a signal of strength rank.
func NewLiveCandidate(pid int, argv []string, rank int) LiveCandidate {
	return LiveCandidate{pid: pid, argv: argv, rank: rank}
}

// Proc is the candidate as a running process, started at start in pane.
func (c LiveCandidate) Proc(start, pane string) LiveProc {
	return NewLiveProc(c.pid, start, pane, 0, c.argv)
}

// PID is the candidate's PID in this node's PID namespace.
func (c LiveCandidate) PID() int { return c.pid }

// PickLiveCandidate disambiguates multiple matches by strongest signal, then target pane env, then target PID
// namespace. It is the pure ranking core of FindLiveClaudeBySessionID: a tie that leaves no unique answer returns
// unique=false.
func PickLiveCandidate(matches []LiveCandidate, wantPane, wantNS string, paneRefsOf func(int) []string, nsOf func(int) string) (LiveCandidate, bool) {
	if len(matches) == 0 {
		return LiveCandidate{}, false
	}
	bestRank := matches[0].rank
	for _, m := range matches[1:] {
		if m.rank < bestRank {
			bestRank = m.rank
		}
	}
	filtered := make([]LiveCandidate, 0, len(matches))
	for _, m := range matches {
		if m.rank == bestRank {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) == 1 {
		return filtered[0], true
	}
	if wantPane != "" && paneRefsOf != nil {
		var inPane []LiveCandidate
		for _, m := range filtered {
			if slices.Contains(paneRefsOf(m.pid), wantPane) {
				inPane = append(inPane, m)
			}
		}
		if len(inPane) == 1 {
			return inPane[0], true
		}
	}
	if wantNS != "" {
		var inNS []LiveCandidate
		for _, m := range filtered {
			if nsOf(m.pid) == wantNS {
				inNS = append(inNS, m)
			}
		}
		if len(inNS) == 1 {
			return inNS[0], true
		}
	}
	return LiveCandidate{}, false
}
