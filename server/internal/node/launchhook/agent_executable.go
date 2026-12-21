package launchhook

// Where a node's login shell found each agent CLI before a launch, and where it found none (#35407): agentExecutable
// in the node root asks the login shell only when the CLI is not on disk, and remembers the answer here.

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Listed is the launcher list a lookup was made against: how many times the login shell's list changed or a refresh or
// rc edit read it again, and how many times the node's PATH setup invalidated it. The zero Listed is before any read.
type Listed struct {
	lookups, invalidated uint64
}

// ListedAs is the launcher list after that many changes or refreshes and that many invalidations.
func ListedAs(lookups, invalidated uint64) Listed {
	return Listed{lookups: lookups, invalidated: invalidated}
}

// ExecutableBook is where the login shell found each CLI, and when and against which list it found none. A miss
// stands while the list it was looked up against does, so that an ordinary read (a launchers.list looks for the Codex
// App's codex on every read) does not start a login shell each time and run past the hub's timeout on a machine with
// slow rc files; a changed list, one a refresh or rc edit read again, or a PATH change looks again. A miss the shell
// settled (it ran the lookup to the end) stands missTTL; one it did not (it exited first or timed out) only retryAfter.
// The zero ExecutableBook is not usable; NewExecutableBook makes one.
type ExecutableBook struct {
	mu         sync.Mutex
	missTTL    time.Duration
	retryAfter time.Duration
	timeout    time.Duration
	entries    map[string]executableEntry
	started    uint64 // lookups started so far: each one's number orders their answers
}

// executableEntry is the last answer for one CLI: a path, or a miss looked up at at against listed that stands ttl.
// seq is the number of the lookup that gave it.
type executableEntry struct {
	path   string
	at     time.Time
	ttl    time.Duration
	listed Listed
	seq    uint64
}

// NewExecutableBook is an ExecutableBook whose settled misses stand missTTL at most, unsettled ones retryAfter, and
// whose lookups each get timeout.
func NewExecutableBook(missTTL, retryAfter, timeout time.Duration) *ExecutableBook {
	return &ExecutableBook{missTTL: missTTL, retryAfter: retryAfter, timeout: timeout,
		entries: map[string]executableEntry{}}
}

// Find is where the login shell finds bin, "" where it does not: the path found before while it is still an
// executable, "" while a miss stands for listed at now, else what lookup answers (the path, and whether the shell
// settled the lookup), remembered either way. An answer is remembered only while no lookup started after it has
// answered: two reads that look at once never let the older answer replace the newer one.
func (b *ExecutableBook) Find(bin string, listed Listed, now time.Time,
	lookup func(context.Context, string) (path string, settled bool)) string {
	b.mu.Lock()
	last, known := b.entries[bin]
	b.mu.Unlock()
	if known && last.path != "" && isExecutable(last.path) {
		return last.path
	}
	if known && last.path == "" && last.listed == listed && now.Sub(last.at) < last.ttl {
		return ""
	}
	b.mu.Lock()
	b.started++
	seq := b.started
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	path, settled := lookup(ctx, bin)
	if path != "" && !isExecutable(path) {
		path = ""
	}
	ttl := b.missTTL
	if !settled {
		ttl = b.retryAfter
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if newer, ok := b.entries[bin]; ok && newer.seq > seq {
		if newer.path != "" {
			return newer.path
		}
		return path
	}
	b.entries[bin] = executableEntry{path: path, at: now, ttl: ttl, listed: listed, seq: seq}
	return path
}

// Forget drops what the book knows of bin.
func (b *ExecutableBook) Forget(bin string) {
	b.mu.Lock()
	delete(b.entries, bin)
	b.mu.Unlock()
}

func isExecutable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows")
}

// The markers around AgentPathScript's answer, so that what the rc files print around it is never read as one.
const (
	agentPathBegin   = "\x01persona-agent-path-begin\x01"
	agentPathEnd     = "\x01persona-agent-path-end\x01"
	agentPathMissing = "\x01persona-agent-path-missing\x01"
)

// AgentPathScript is the login-shell script that looks bin up (quoted: bin quoted for that shell, POSIX or, when
// windows, PowerShell). It prints the path between agentPathBegin and agentPathEnd, or agentPathMissing once the lookup
// has run and found nothing; a shell that stops before or during the lookup prints neither (ParseAgentPath). On
// Windows Get-Command must not stop the script on a missing command, or the miss could not be told from such a stop.
func AgentPathScript(windows bool, quoted string) string {
	if windows {
		return "$personaAgentCommand = Get-Command -Name " + quoted +
			" -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1; " +
			"if ($personaAgentCommand) { [Console]::Out.Write('" + agentPathBegin + "' + $personaAgentCommand.Source + '" +
			agentPathEnd + "') } else { [Console]::Out.Write('" + agentPathMissing + "') }"
	}
	return `if __persona_agent_path=$(builtin command -v ` + quoted + `); then
  builtin printf '\001persona-agent-path-begin\001%s\001persona-agent-path-end\001' "$__persona_agent_path"
else builtin printf '\001persona-agent-path-missing\001'; fi`
}

// ParseAgentPath reads what AgentPathScript printed: the absolute path it found, and settled when the lookup ran to
// the end ("" and settled: no such executable, also for a function or alias of that name; unsettled: the shell
// stopped first). An rc child can hold stdout open even when the lookup never ran, so only the markers count.
func ParseAgentPath(out string) (path string, settled bool) {
	_, body, began := strings.Cut(out, agentPathBegin)
	path, _, ended := strings.Cut(body, agentPathEnd)
	if !began || !ended || strings.ContainsAny(path, "\r\n") || !filepath.IsAbs(path) {
		return "", began && ended || strings.Contains(out, agentPathMissing)
	}
	return path, true
}
