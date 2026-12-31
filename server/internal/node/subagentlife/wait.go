package subagentlife

// Background commands that only wait (#6045, docs/protocol/agent-states.md "Unified states"). An agent whose turn
// ended is Working while its background commands run (#2935); many of them only wait for something: a sleep, a loop
// that checks CI every half minute, gh … --watch, tail -f. Those show apart from real work. Claude Code runs each
// background command in a shell of its own under the session's claude, sourcing its shell snapshot
// (shell-snapshots/snapshot-…); the processes under those shells say what the commands do.
//
// One ps of the whole process table, at most every bgWaitEvery and only while an agent has background commands or
// Monitors; CPU is what the processes used between two of them.
//
// Gone background commands (#24262). The transcript has a background command running until its <task-notification>,
// TaskStop or KillShell; one killed from outside (the machine or claude restarted, its shell died) never gets one. Each
// command is judged on its own, so a dead one among live ones is not kept: one started before the session's claude
// process was (Claude Code keeps its background work in the process that started it), and, after a turn, one whose own
// shell has been missing from under the claude (bgshellfd.go tells which task a shell runs). Those leave
// Session.Background for its ended ones, status ended.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	bgWaitEvery = 20 * time.Second // one ps at most this often
	// bgProbeAge: a process younger than this is a check a waiting loop runs now and then (gh pr checks, curl, ssh
	// test -f …); a build or a download that goes on is seen at the next look.
	bgProbeAge = 10 * time.Second
	// bgBusyCPU: the share of one core the background commands may use between two looks and still be waiting.
	bgBusyCPU = 0.02
	// bgOutputQuiet: a process nothing here knows waits only when no background command wrote output for this long.
	bgOutputQuiet = 2 * time.Minute
	// bgStallAfter: a known worker (a build, tests, a download) that used no CPU at any look for this long, while no
	// background command wrote output, looks stalled (a test hung on a lock, an esbuild service nobody talks to any more,
	// #13744), and Session.BackgroundStalledSince says so; the manager no longer keeps a finished turn Working for
	// stalled background commands alone (#16418). A build waiting on the network or a test on a database for a few
	// minutes is not reported.
	bgStallAfter = 10 * time.Minute
	// bgZombieStallAfter: the same for a process nothing here knows (a cmp reading a stdin nobody writes to), or a
	// command Claude Code's timeout moved to the background with no waiter under it (#16418). Those are no build that
	// waits on the network: no CPU and no output for this long and they are reported stalled, not waiting. A waiter
	// (sleep, watch, tail -f, gh … --watch) the agent started is never stalled.
	bgZombieStallAfter = 3 * time.Minute
	// bgMissingShellAfter: a background command the transcript still has running, while the session's claude runs and
	// its own shell was under it at no look after the turn for this long and it wrote no output (a shell that ended with no
	// notification, #16418, #24262): gone. Only background commands: a Monitor or a subagent is not judged by its shell.
	bgMissingShellAfter = 2 * time.Minute
	// bgStartSlack: a background command or Monitor whose transcript start is this much older than the session's claude
	// process was started by an earlier claude, which took it along when it ended (#24262). The margin covers ps's whole
	// seconds and a small step of the clock.
	bgStartSlack = time.Minute
	// bgEndedKept: the gone commands added to the ended ones keep them as many as the transcript does (Claude Code's 8).
	bgEndedKept = 8
)

type bgVerdict int

const (
	bgUnknown bgVerdict = iota // no look to compare with yet, or no background command found: Working, as before
	bgWorking
	bgWaiting
)

// ProcessRow is one process: its parent, the CPU it used so far, how long it has run, its command line.
type ProcessRow struct {
	ppid int
	cpu  time.Duration
	age  time.Duration
	args string
}

// NewProcessRow builds one observed process row for tests and external probes.
func NewProcessRow(ppid int, cpu, age time.Duration, args string) ProcessRow {
	return ProcessRow{ppid: ppid, cpu: cpu, age: age, args: args}
}

// Claude is a live Claude process the node reports for its sessions.
type Claude struct {
	sessionID string
	pid       int
}

// NewClaude builds a process view.
func NewClaude(sessionID string, pid int) Claude { return Claude{sessionID: sessionID, pid: pid} }

// SessionID is the session the process has open.
func (c Claude) SessionID() string { return c.sessionID }

// PID is the process id.
func (c Claude) PID() int { return c.pid }

// taskOutputName is the base name of a Claude Code task output file ("<id>.output") under a
// "tasks" directory, "" when the path is not such a file.
func taskOutputName(path string) string {
	base := filepath.Base(path)
	if filepath.Base(filepath.Dir(path)) != "tasks" || !strings.HasSuffix(base, ".output") || base == ".output" {
		return ""
	}
	return base
}

// bgWatch keeps the last two looks at the process table and whose claude each session is.
type Watch struct {
	mu        sync.Mutex
	at        time.Time
	now, prev map[int]ProcessRow
	window    time.Duration        // between prev and now
	claudes   map[string]int       // session id → its claude's pid
	shared    map[string]bool      // session id → more than one live claude has it open: none of its commands is judged gone
	busyAt    map[string]time.Time // session id → the latest look its background commands used CPU at, or first seen
	// lostAt: session id → background command → the first of the looks in a row after a turn that found no shell of it.
	lostAt map[string]map[proto.BackgroundTaskID]time.Time
	// goneAt: session id → background command judged gone by its missing shell → its last sign of life. It holds across a
	// turn: a notification that did not come while the agent was idle does not come later.
	goneAt  map[string]map[proto.BackgroundTaskID]time.Time
	stdout  map[int]shellOut                // a task shell's pid → what its stdout is (bgshellfd.go), read once per shell
	ps      func() map[int]ProcessRow       // a variable for tests
	fd1     func(pids []int) map[int]string // a variable for tests (shellStdout)
	agyIdle map[int]agyIdleObservation      // ACP worker PID → the last observation of its command processes
}

// shellOut is what a task shell's stdout was found to be: the base name of the task output file it is ("" for none),
// and when the shell started, so a pid used again is read again.
type shellOut struct {
	started time.Time
	name    string
}

// Settle moves gone tasks and judges the rest, with the live claudes from claudes (for a new look).
func (w *Watch) Settle(s *proto.Session, claudes func() []Claude) {
	s.BackgroundWaiting, s.BackgroundStalledSince = false, 0
	turnOver := s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked
	if !turnOver {
		w.shellSeen(s.SessionID) // a missing shell is counted from looks after a turn, not across one
	}
	if !waitableTasks(s.Background) {
		return
	}
	EndGone(s, w.goneTasks(s.SessionID, s.Background, turnOver, claudes))
	if !turnOver || !waitableTasks(s.Background) {
		return
	}
	waiting, since := w.judge(s.SessionID, s.Background, claudes)
	s.BackgroundWaiting = waiting
	s.BackgroundStalledSince = proto.UnixTime32Of(since)
}

// judge looks at a session's background commands (claudes: the live claudes, for a new look): whether they only wait,
// and, when they look stalled, the time of the last sign of life (zero when they do not). Stalled: a known worker that
// used no CPU at any look and wrote no output for bgStallAfter; a process nothing here knows, or a command moved from
// the foreground with no waiter under it, for bgZombieStallAfter. A stalled session is never waiting. With no shell
// under the claude there is no verdict: goneTasks judges each command whose shell is missing.
func (w *Watch) judge(session string, tasks []proto.BackgroundTask, claudes func() []Claude) (waiting bool, stalledSince time.Time) {
	now, prev, window, pid := w.look(session, claudes)
	if pid == 0 || prev == nil || len(now) == 0 {
		return false, time.Time{}
	}
	tree := scanBgTree(pid, now, prev, window)
	idle := w.idleFor(session, tree.cpu > 0)
	if !tree.found {
		return false, time.Time{}
	}
	var after time.Duration
	switch {
	case tree.worker:
		after = bgStallAfter
	case tree.unknown, allMovedFromForeground(tasks) && !tree.waiter:
		after = bgZombieStallAfter
	}
	if after > 0 {
		if last := w.quietSince(w.at.Add(-idle), tasks); w.at.Sub(last) >= after {
			return false, last
		}
	}
	return tree.verdict(window, outputQuiet(tasks, w.at)) == bgWaiting, time.Time{}
}

// quietSince is the later of from and the last output of tasks: since when nothing showed a sign of life.
func (w *Watch) quietSince(from time.Time, tasks []proto.BackgroundTask) time.Time {
	if out := LastOutput(tasks); out.After(from) {
		return out
	}
	return from
}

// goneTasks is the session's background commands and Monitors no claude can report on any more, each with the time of
// its last sign of life (#24262):
//   - one started before the session's claude process was, by bgStartSlack: Claude Code keeps background work in the
//     process that started it, and a new one (claude --resume, a restart) never takes it over;
//   - after a turn, a background command whose own shell was under the claude at no look for bgMissingShellAfter, and
//     that wrote no output meanwhile. A shell is told by the task output file its stdout is; while one task shell under
//     the claude cannot be told so (an older Claude Code that pipes it, no way to read it here), none is judged this way.
//     Once gone it stays so, across a turn too, until it writes output again or its shell is seen.
//
// None when no live claude has the session open, or more than one does: nothing then says which process ran what.
func (w *Watch) goneTasks(session string, tasks []proto.BackgroundTask, turnOver bool, claudes func() []Claude) map[proto.BackgroundTaskID]time.Time {
	now, _, _, pid := w.look(session, claudes)
	w.mu.Lock()
	at, shared := w.at, w.shared[session]
	w.mu.Unlock()
	claude, ok := now[pid]
	if pid == 0 || !ok || shared {
		return nil
	}
	gone := map[proto.BackgroundTaskID]time.Time{}
	started := at.Add(-claude.age)
	for _, t := range tasks {
		if t.ID == "" || t.Kind != proto.BackgroundTaskKindShell && t.Kind != proto.BackgroundTaskKindMonitor {
			continue
		}
		if !t.StartedAt.IsZero() && t.StartedAt.Before(started.Add(-bgStartSlack)) {
			gone[t.ID] = earlier(started, w.quietSince(t.StartedAt, []proto.BackgroundTask{t}))
		}
	}
	var names map[string]bool
	known := false
	if turnOver {
		names, known = w.shellNames(pid, now, at)
	}
	w.mu.Lock()
	lost, judged := w.lostAt[session], w.goneAt[session]
	nextLost, nextGone := map[proto.BackgroundTaskID]time.Time{}, map[proto.BackgroundTaskID]time.Time{}
	var missing []proto.BackgroundTask
	for _, t := range tasks {
		if t.ID == "" || t.Kind != proto.BackgroundTaskKindShell {
			continue
		}
		if _, ok := gone[t.ID]; ok {
			continue
		}
		if known && (names[string(t.ID)+".output"] || t.OutputFile != "" && names[filepath.Base(t.OutputFile)]) {
			continue // its shell runs
		}
		if last, ok := judged[t.ID]; ok {
			nextGone[t.ID] = last
			continue
		}
		if !known {
			continue
		}
		first, seen := lost[t.ID]
		if !seen || first.After(at) {
			first = at
		}
		nextLost[t.ID] = first
		if at.Sub(first) >= bgMissingShellAfter {
			missing = append(missing, t)
		}
	}
	w.lostAt = putTaskTimes(w.lostAt, session, nextLost)
	w.mu.Unlock()
	for id, last := range nextGone {
		if out := LastOutput(taskOf(tasks, id)); out.After(last) {
			delete(nextGone, id) // it wrote output since: not gone after all
			continue
		}
		gone[id] = last
	}
	for _, t := range missing {
		if last := w.quietSince(nextLost[t.ID], []proto.BackgroundTask{t}); at.Sub(last) >= bgMissingShellAfter {
			nextGone[t.ID], gone[t.ID] = last, last
		}
	}
	w.mu.Lock()
	w.goneAt = putTaskTimes(w.goneAt, session, nextGone)
	w.mu.Unlock()
	return gone
}

// shellNames is the base name of the task output file each task shell under the claude writes its stdout to, and
// whether every one of them was told so (true when there is none: then no background command has a shell).
func (w *Watch) shellNames(claude int, now map[int]ProcessRow, at time.Time) (map[string]bool, bool) {
	var shells, unread []int
	for pid, r := range now {
		if r.ppid == claude && taskShell(r.args) {
			shells = append(shells, pid)
		}
	}
	w.mu.Lock()
	for _, pid := range shells {
		if o, ok := w.stdout[pid]; !ok || !sameStart(o.started, at.Add(-now[pid].age)) {
			unread = append(unread, pid)
		}
	}
	read := w.fd1
	w.mu.Unlock()
	if len(unread) > 0 {
		if read == nil {
			read = shellStdout
		}
		got := read(unread) // lsof on macOS: outside the lock
		w.mu.Lock()
		if w.stdout == nil {
			w.stdout = map[int]shellOut{}
		}
		for _, pid := range unread {
			if path, ok := got[pid]; ok {
				w.stdout[pid] = shellOut{started: at.Add(-now[pid].age), name: taskOutputName(path)}
			}
		}
		w.mu.Unlock()
	}
	names := map[string]bool{}
	known := true
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, pid := range shells {
		o, ok := w.stdout[pid]
		if !ok || o.name == "" {
			known = false
			continue
		}
		names[o.name] = true
	}
	return names, known
}

// sameStart: two start times of a process, each a look's time less its whole-second age, are one start.
func sameStart(a, b time.Time) bool {
	d := a.Sub(b)
	return d < 2*time.Second && d > -2*time.Second
}

// putTaskTimes sets the session's times in m, dropping its entry when there are none.
func putTaskTimes(m map[string]map[proto.BackgroundTaskID]time.Time, session string, times map[proto.BackgroundTaskID]time.Time) map[string]map[proto.BackgroundTaskID]time.Time {
	if len(times) == 0 {
		delete(m, session)
		return m
	}
	if m == nil {
		m = map[string]map[proto.BackgroundTaskID]time.Time{}
	}
	m[session] = times
	return m
}

// taskOf is the task with that id, as a list of it alone (none when there is none).
func taskOf(tasks []proto.BackgroundTask, id proto.BackgroundTaskID) []proto.BackgroundTask {
	for i, t := range tasks {
		if t.ID == id {
			return tasks[i : i+1]
		}
	}
	return nil
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// shellSeen ends the session's runs of looks that found a command's shell missing (not the commands judged gone).
func (w *Watch) shellSeen(session string) {
	w.mu.Lock()
	delete(w.lostAt, session)
	w.mu.Unlock()
}

// endGone moves the background tasks in gone from s's running ones to its ended ones, status ended at their last sign
// of life, so the bar above the composer leads with work that still runs and times only that (#24262). One whose last
// sign of life is older than the ended ones are kept for just leaves.
func EndGone(s *proto.Session, gone map[proto.BackgroundTaskID]time.Time) {
	if len(gone) == 0 {
		return
	}
	ended := slices.Clone(s.BackgroundEnded())
	var kept []proto.BackgroundTask
	for _, t := range s.Background {
		at, ok := gone[t.ID]
		if !ok {
			kept = append(kept, t)
			continue
		}
		if time.Since(at) < WorkflowKeep {
			t.Status, t.EndedAt = proto.BackgroundTaskStatusEnded, &at
			ended = append(ended, t)
		}
	}
	s.Background = kept
	slices.SortStableFunc(ended, func(a, b proto.BackgroundTask) int { return endedAt(a).Compare(endedAt(b)) })
	if n := len(ended) - bgEndedKept; n > 0 {
		ended = ended[n:]
	}
	s.SetBackgroundEnded(ended)
}

func endedAt(t proto.BackgroundTask) time.Time {
	if t.EndedAt == nil {
		return time.Time{}
	}
	return *t.EndedAt
}

// allMovedFromForeground: the running background commands are all ones Claude Code's timeout moved there (#16418).
func allMovedFromForeground(tasks []proto.BackgroundTask) bool {
	shells := 0
	for _, t := range tasks {
		if t.Kind != proto.BackgroundTaskKindShell {
			continue
		}
		if !t.MovedFromForeground {
			return false
		}
		shells++
	}
	return shells > 0
}

// idleFor is how long the session's background commands have used no CPU at any look, as of the current look: busy
// says whether they used some since the previous one. The first time a session is asked about counts as busy, so a
// stall is only ever judged on what this node saw.
func (w *Watch) idleFor(session string, busy bool) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.busyAt == nil {
		w.busyAt = map[string]time.Time{}
	}
	last, seen := w.busyAt[session]
	if busy || !seen || last.After(w.at) {
		w.busyAt[session] = w.at
		return 0
	}
	return w.at.Sub(last)
}

// waitableTasks: background commands or Monitors, the kinds that are processes here (agents and workflows are work).
func waitableTasks(tasks []proto.BackgroundTask) bool {
	return slices.ContainsFunc(tasks, func(t proto.BackgroundTask) bool {
		return t.Kind == proto.BackgroundTaskKindShell || t.Kind == proto.BackgroundTaskKindMonitor
	})
}

// look takes a new look at the process table when the last one is bgWaitEvery old, and gives the last two and the
// pid of the session's claude. A look much older than that has nothing to compare with.
func (w *Watch) look(session string, claudes func() []Claude) (now, prev map[int]ProcessRow, window time.Duration, pid int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshLocked(time.Now(), claudes)
	return w.now, w.prev, w.window, w.claudes[session]
}

func (w *Watch) refreshLocked(t time.Time, claudes func() []Claude) {
	if w.now == nil || t.Sub(w.at) >= bgWaitEvery {
		take := w.ps
		if take == nil {
			take = psTable
		}
		w.prev, w.window = w.now, t.Sub(w.at)
		if t.Sub(w.at) > 3*bgWaitEvery {
			w.prev = nil
		}
		w.now, w.at = take(), t
		w.claudes, w.shared = map[string]int{}, map[string]bool{}
		for _, c := range claudes() {
			if c.SessionID() == "" {
				continue
			}
			if p, ok := w.claudes[c.SessionID()]; ok && p != c.PID() {
				w.shared[c.SessionID()] = true
			}
			w.claudes[c.SessionID()] = c.PID()
		}
		for id := range w.busyAt { // a claude that is gone takes its history with it
			if _, ok := w.claudes[id]; !ok {
				delete(w.busyAt, id)
			}
		}
		for id := range w.lostAt {
			if _, ok := w.claudes[id]; !ok {
				delete(w.lostAt, id)
			}
		}
		for id := range w.goneAt {
			if _, ok := w.claudes[id]; !ok {
				delete(w.goneAt, id)
			}
		}
		for pid := range w.stdout { // a shell that ended
			if _, ok := w.now[pid]; !ok {
				delete(w.stdout, pid)
			}
		}
		for pid, seen := range w.agyIdle {
			if _, live := w.now[pid]; !live || t.Sub(seen.at) > 3*bgWaitEvery {
				delete(w.agyIdle, pid)
			}
		}
	}
}

// psTable is every process (ps -axo …); nil where there is no ps (Windows) or it fails.
func psTable() map[int]ProcessRow {
	if runtime.GOOS == "windows" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,time=,etime=,args=").Output()
	if err != nil {
		return nil
	}
	return parsePS(out)
}

func parsePS(out []byte) map[int]ProcessRow {
	rows := map[int]ProcessRow{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		f := strings.Fields(string(line))
		if len(f) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		rows[pid] = ProcessRow{ppid: ppid, cpu: psDuration(f[2]), age: psDuration(f[3]), args: strings.Join(f[4:], " ")}
	}
	return rows
}

// psDuration reads ps's times: "[[dd-]hh:]mm:ss[.ff]" (CPU time on macOS is "m:ss.ff").
func psDuration(s string) time.Duration {
	var d time.Duration
	if day, rest, ok := strings.Cut(s, "-"); ok {
		n, _ := strconv.Atoi(day)
		d, s = time.Duration(n)*24*time.Hour, rest
	}
	parts := strings.Split(s, ":")
	unit := []time.Duration{time.Second, time.Minute, time.Hour}
	for i := len(parts) - 1; i >= 0; i-- {
		k := len(parts) - 1 - i
		if k >= len(unit) {
			break
		}
		v, _ := strconv.ParseFloat(parts[i], 64)
		d += time.Duration(v * float64(unit[k]))
	}
	return d
}

// judgeBackground says what the background commands under the claude with that pid do: waiting when every process
// there waits (or is a shell or a filter in their pipes) and they used next to no CPU between the two looks; working
// when one is a known worker, or they used CPU, or one nothing here knows runs while their output still grows.
func judgeBackground(claude int, now, prev map[int]ProcessRow, window time.Duration, quiet bool) bgVerdict {
	return scanBgTree(claude, now, prev, window).verdict(window, quiet)
}

// bgTree is what one look found under a claude's background commands.
type bgTree struct {
	found   bool          // at least one background command's shell
	cpu     time.Duration // the CPU they used between the two looks
	worker  bool          // a known worker runs there (a build, tests, a download)
	unknown bool          // a process nothing here knows runs there
	waiter  bool          // a process that only waits runs there (sleep, watch, tail -f, gh … --watch)
}

func scanBgTree(claude int, now, prev map[int]ProcessRow, window time.Duration) bgTree {
	kids := map[int][]int{}
	for pid, r := range now {
		kids[r.ppid] = append(kids[r.ppid], pid)
	}
	var shells []int
	for _, c := range kids[claude] {
		if taskShell(now[c].args) {
			shells = append(shells, c)
		}
	}
	if len(shells) == 0 || window <= 0 {
		return bgTree{}
	}
	tree := bgTree{found: true}
	for queue := shells; len(queue) > 0; {
		pid := queue[0]
		queue = append(queue[1:], kids[pid]...)
		r := now[pid]
		if p, ok := prev[pid]; ok && r.age >= p.age && r.cpu >= p.cpu {
			tree.cpu += r.cpu - p.cpu
		} else if r.age <= window {
			tree.cpu += r.cpu // started since the last look
		}
		if r.age < bgProbeAge || slices.Contains(shells, pid) {
			continue
		}
		switch processKind(r.args) {
		case procWorker:
			tree.worker = true
		case procOther:
			tree.unknown = true
		case procWait:
			tree.waiter = true
		}
	}
	return tree
}

func (t bgTree) verdict(window time.Duration, quiet bool) bgVerdict {
	switch {
	case !t.found:
		return bgUnknown
	case float64(t.cpu) > bgBusyCPU*float64(window), t.worker, t.unknown && !quiet:
		return bgWorking
	}
	return bgWaiting
}

// taskShell: the shell Claude Code runs a command in (it sources its shell snapshot first).
func taskShell(args string) bool {
	return shellNames[procName(args)] && strings.Contains(args, "shell-snapshots/snapshot-")
}

type procKind int

const (
	procOther  procKind = iota // judged by its CPU and the output
	procWait                   // waits: sleep, a watch
	procPart                   // a shell, a wrapper or a filter in a pipe
	procWorker                 // does work: builds, tests, downloads, copies
)

var (
	shellNames = set("sh", "bash", "zsh", "dash", "ksh", "fish")
	waitNames  = set("sleep", "gsleep", "watch", "inotifywait", "fswatch", "wait4path")
	partNames  = set("timeout", "gtimeout", "nohup", "env", "nice", "stdbuf", "caffeinate", "xargs", "tee", "grep",
		"egrep", "fgrep", "rg", "awk", "gawk", "mawk", "sed", "gsed", "cat", "head", "cut", "tr", "wc", "sort", "uniq",
		"jq", "date", "true", "test", "pgrep", "ps")
	workerNames = set("go", "cargo", "rustc", "make", "gmake", "cmake", "ninja", "bazel", "gcc", "g++", "cc", "c++",
		"clang", "clang++", "ld", "swift", "swiftc", "swift-frontend", "swift-build", "xcodebuild", "gradle", "gradlew",
		"mvn", "javac", "kotlinc", "tsc", "esbuild", "webpack", "rollup", "jest", "vitest", "pytest", "npm", "npx",
		"pnpm", "yarn", "bun", "pip", "pip3", "uv", "poetry", "curl", "wget", "aria2c", "rsync", "scp", "sftp", "git",
		"git-remote-https", "docker", "podman", "ffmpeg", "tar", "zip", "unzip", "xz", "gzip", "zstd", "brew", "apt",
		"apt-get", "turbo")
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func procName(args string) string {
	first, _, _ := strings.Cut(args, " ")
	return strings.TrimPrefix(filepath.Base(first), "-")
}

func processKind(args string) procKind {
	name := procName(args)
	f := strings.Fields(args)
	switch {
	case waitNames[name]:
		return procWait
	case name == "tail": // follows a file, or a filter in a pipe
		if slices.ContainsFunc(f[1:], func(a string) bool {
			return a == "-f" || a == "-F" || a == "--follow" || strings.HasPrefix(a, "--follow=")
		}) {
			return procWait
		}
		return procPart
	case name == "gh": // gh pr checks --watch, gh run watch
		if slices.Contains(f, "--watch") || len(f) > 2 && f[1] == "run" && f[2] == "watch" {
			return procWait
		}
		return procOther
	case shellNames[name] || partNames[name]:
		return procPart
	case workerNames[name]:
		return procWorker
	}
	return procOther
}

// outputQuiet: no background command wrote output for bgOutputQuiet (the files it writes to; true when none is known).
func outputQuiet(tasks []proto.BackgroundTask, now time.Time) bool {
	return now.Sub(LastOutput(tasks)) >= bgOutputQuiet
}

// lastOutput is when a background command last wrote to its output file (zero when none is known).
func LastOutput(tasks []proto.BackgroundTask) time.Time {
	var last time.Time
	for _, t := range tasks {
		if t.OutputFile == "" {
			continue
		}
		if st, err := os.Stat(t.OutputFile); err == nil && st.ModTime().After(last) {
			last = st.ModTime()
		}
	}
	return last
}

// SetProcessProbe overrides the whole process-table read used by one Watch; tests inject a table this way.
func (w *Watch) SetProcessProbe(probe func() map[int]ProcessRow) {
	w.mu.Lock()
	w.ps = probe
	w.mu.Unlock()
}

// SeedLookForTest makes the Watch treat rows as its current look at at, with no process read.
func (w *Watch) SeedLookForTest(at time.Time, rows map[int]ProcessRow) {
	w.mu.Lock()
	w.at, w.now = at, rows
	w.window = 0
	w.prev = nil
	w.claudes = map[string]int{}
	w.shared = map[string]bool{}
	w.mu.Unlock()
}

// LookTimeForTest returns the last look time and its window.
func (w *Watch) LookTimeForTest() (at time.Time, window time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at, w.window
}

// WaitEvery is the minimum interval between process-table looks.
const WaitEvery = bgWaitEvery

// StallAfter is how long a known worker may use no CPU before it is reported stalled.
const StallAfter = bgStallAfter

// OutputQuiet is how long no background command output may appear before it waits.
const OutputQuiet = bgOutputQuiet
