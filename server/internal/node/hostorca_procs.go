package node

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orca"
)

// orcaProc is an agent process in front in one of Orca's terminals. The canonical value lives in the execution
// domain as orca.Proc; this node value keeps its unexported fields so the package's white-box fixtures and tests
// construct and read it unchanged.
type orcaProc struct {
	pid   int
	agent string // claude | codex | traex | omp | agy
	cwd   string
	start time.Time // when it started (to the second; zero when unknown)
	birth string    // macOS process identity for a later directory lookup
}

func orcaProcFromDomain(p orca.Proc) orcaProc {
	return orcaProc{pid: p.Pid(), agent: p.Agent(), cwd: p.Cwd(), start: p.Start(), birth: p.Birth()}
}

func (p orcaProc) toDomain() orca.Proc {
	return orca.NewProc(p.pid, p.agent, p.cwd, p.start, p.birth)
}

func orcaProcsFromDomain(in map[string][]orca.Proc) map[string][]orcaProc {
	out := make(map[string][]orcaProc, len(in))
	for pane, ps := range in {
		rows := make([]orcaProc, len(ps))
		for i, p := range ps {
			rows[i] = orcaProcFromDomain(p)
		}
		out[pane] = rows
	}
	return out
}

func orcaProcMapToDomain(in map[int]orcaProc) map[int]orca.Proc {
	out := make(map[int]orca.Proc, len(in))
	for pid, p := range in {
		out[pid] = p.toDomain()
	}
	return out
}

// orcaPaneOf is the Orca pane key in a process's environment listing ("" when none, or nested in a host inside
// Orca's terminal). The implementation lives in the orca execution package.
func orcaPaneOf(env string) string { return orca.PaneOf(env) }

// agentOfCmd identifies the agent from its command line. It stays in node because the Windows process scan and the
// Claude scanner share it, including the platform-specific program-name normalization.
func agentOfCmd(argv []string) string {
	if isClaudeCmd(argv) {
		return "claude"
	}
	if len(argv) == 0 {
		return ""
	}
	switch progName(argv[0]) {
	case "codex":
		return "codex"
	case traexAgent, "traecli":
		return traexAgent
	case ompAgent:
		return ompAgent
	case "node", "bun":
		if len(argv) > 1 && (progName(argv[1]) == "codex" || strings.Contains(filepath.ToSlash(argv[1]), "/codex/")) {
			return "codex"
		}
	}
	return ""
}

// orcaAgentOfCmd is agentOfCmd for Orca's scans on Linux and macOS, which also take the Antigravity CLI. The
// execution package keeps its own copy for the moved scanner; the node-side close inspection keeps using this one so
// the Windows program normalization is unchanged.
func orcaAgentOfCmd(argv []string) string {
	if k := agentOfCmd(argv); k != "" {
		return k
	}
	if len(argv) > 0 && progName(argv[0]) == agyAgent {
		return agyAgent
	}
	return ""
}

// scanOrcaProcs lists this user's supported agent processes in front in Orca's terminals. Linux and the macOS/ps path
// are implemented in the orca execution package; Windows reads the process table through scanOrcaProcsOS here.
func scanOrcaProcs() (map[string][]orcaProc, error) {
	if runtime.GOOS == "windows" {
		return scanOrcaProcsOS()
	}
	procs, err := orca.Scan()
	return orcaProcsFromDomain(procs), err
}

func parseOrcaPSArgs(s string, now time.Time) map[int]orcaProc {
	parsed := orca.ParsePSArgs(s, now)
	out := make(map[int]orcaProc, len(parsed))
	for pid, p := range parsed {
		out[pid] = orcaProcFromDomain(p)
	}
	return out
}

func parseEtime(s string) (time.Duration, bool) { return orca.ParseEtime(s) }

func parseOrcaPSEnv(s string, cands map[int]orcaProc, owners map[int]int) map[string][]orcaProc {
	return orcaProcsFromDomain(orca.ParsePSEnv(s, orcaProcMapToDomain(cands), owners))
}

// statPPIDTTY reads /proc/<pid>/stat's ppid and tty_nr. It is shared with the Codex takeover scan, so it stays in
// the node process kernel.
func statPPIDTTY(pid int) (ppid int, tty string, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, "", false
	}
	f := strings.Fields(s[i+1:]) // state ppid pgrp session tty_nr …
	if len(f) < 5 {
		return 0, "", false
	}
	ppid, err = strconv.Atoi(f[1])
	return ppid, f[4], err == nil
}

// procInFront reads /proc/<pid>/stat: not stopped, and its process group is the terminal's foreground group.
func procInFront(stat string) bool { return termhost.OrcaProcInFront(stat) }
