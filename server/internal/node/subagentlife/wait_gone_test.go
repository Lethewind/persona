package subagentlife

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// goneRig is a node's background watch over a fake process table: the claude of session s1 (pid 100, started an hour
// ago) and the task shells under it, each with the stdout a fake fd lookup reports.
type goneRig struct {
	w       *Watch
	shells  map[int]string // shell pid → its stdout; "" when it is no file (a pipe); absent from reads when unreadable
	hidden  map[int]bool   // shells whose stdout cannot be read at all
	reads   int            // shells the fd lookup was asked about
	claudes []Claude
}

func newGoneRig(shells map[int]string) *goneRig {
	r := &goneRig{w: &Watch{}, shells: shells, hidden: map[int]bool{}, claudes: []Claude{{pid: 100, sessionID: "s1"}}}
	r.w.ps = func() map[int]ProcessRow {
		m := map[int]ProcessRow{100: {ppid: 1, age: time.Hour, args: "/usr/local/bin/claude --resume"}}
		for pid := range r.shells {
			m[pid] = row(100, 30*time.Minute, 0, taskShellArgs)
			m[pid+1000] = row(pid, 30*time.Minute, 0, "sleep 900")
		}
		return m
	}
	r.w.fd1 = func(pids []int) map[int]string {
		r.reads += len(pids)
		out := map[int]string{}
		for _, pid := range pids {
			if path, ok := r.shells[pid]; ok && !r.hidden[pid] {
				out[pid] = path
			}
		}
		return out
	}
	return r
}

// settle takes a new look at the table (one is due) and settles a session with tasks in status.
func (r *goneRig) settle(status string, tasks ...proto.BackgroundTask) proto.Session {
	s := proto.Session{SessionID: "s1", Status: status, Background: append([]proto.BackgroundTask(nil), tasks...)}
	r.w.at = r.w.at.Add(-bgWaitEvery)
	r.w.Settle(&s, func() []Claude { return r.claudes })
	return s
}

// missingFor says the command's shell has been missing at every look for d.
func (r *goneRig) missingFor(id proto.BackgroundTaskID, d time.Duration) {
	if r.w.lostAt == nil {
		r.w.lostAt = map[string]map[proto.BackgroundTaskID]time.Time{}
	}
	if r.w.lostAt["s1"] == nil {
		r.w.lostAt["s1"] = map[proto.BackgroundTaskID]time.Time{}
	}
	r.w.lostAt["s1"][id] = time.Now().Add(-d)
}

func shellTask(id proto.BackgroundTaskID, started time.Time, out string) proto.BackgroundTask {
	return proto.BackgroundTask{ID: id, Kind: proto.BackgroundTaskKindShell, Command: "sleep 900", OutputFile: out, StartedAt: started}
}

func taskIDs(tasks []proto.BackgroundTask) []proto.BackgroundTaskID {
	var out []proto.BackgroundTaskID
	for _, t := range tasks {
		out = append(out, t.ID)
	}
	return out
}

func wantIDs(t *testing.T, what string, tasks []proto.BackgroundTask, want ...proto.BackgroundTaskID) {
	t.Helper()
	got := taskIDs(tasks)
	if len(got) != len(want) {
		t.Fatalf("%s: %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
}

const taskDir = "/tmp/claude-501/-home-me-w/s1/tasks/"

// One of two background commands lost its shell (killed from outside, no notification), the other runs (#24262): the
// dead one leaves the running ones once its own shell was missing for the grace, though another shell of the session
// is alive; the live one stays, and is the one the bar times. Its fd is read once, not at every look.
func TestGoneCommandsOneDeadOneAlive(t *testing.T) {
	out := quietOutput(t)
	r := newGoneRig(map[int]string{200: taskDir + "b1.output"})
	started := time.Now().Add(-10 * time.Minute)
	b1, b2 := shellTask("b1", started, out), shellTask("b2", started, out)
	s := r.settle(proto.StatusIdle, b2, b1)
	wantIDs(t, "missing at one look is not gone yet", s.Background, "b2", "b1")
	r.missingFor("b2", bgMissingShellAfter+time.Minute)
	s = r.settle(proto.StatusIdle, b2, b1)
	wantIDs(t, "running", s.Background, "b1")
	wantIDs(t, "ended", s.BackgroundEnded(), "b2")
	if e := s.BackgroundEnded()[0]; e.Status != proto.BackgroundTaskStatusEnded || e.EndedAt == nil || e.EndedAt.After(time.Now()) {
		t.Fatalf("ended entry %+v", e)
	}
	if !s.BackgroundWaiting || s.BackgroundStalledSince != 0 {
		t.Fatalf("the live one sleeps: waiting %v stalled %v", s.BackgroundWaiting, s.BackgroundStalledSince)
	}
	if r.reads != 1 {
		t.Fatalf("read the shell's stdout %d times", r.reads)
	}
	// A new turn does not bring the dead one back: its notification never came while the agent was idle.
	s = r.settle(proto.StatusWorking, b2, b1)
	wantIDs(t, "running during the next turn", s.Background, "b1")
	s = r.settle(proto.StatusIdle, b2, b1)
	wantIDs(t, "running after it", s.Background, "b1")
	// Output written since is a sign of life.
	_ = os.Chtimes(out, time.Now(), time.Now())
	s = r.settle(proto.StatusIdle, b2, b1)
	wantIDs(t, "output again", s.Background, "b2", "b1")
}

// Every background command lost its shell, a Monitor still runs: each command leaves the running ones by itself, so
// nothing is left timing in the bar, and the Monitor is kept (it is not judged by a shell). With nothing left, the
// session neither waits nor stalls: its turn is simply over.
func TestGoneCommandsAllDead(t *testing.T) {
	out := quietOutput(t)
	r := newGoneRig(nil)
	started := time.Now().Add(-10 * time.Minute)
	b1, b2 := shellTask("b1", started, out), shellTask("b2", started, out)
	monitor := proto.BackgroundTask{ID: "m1", Kind: proto.BackgroundTaskKindMonitor, StartedAt: started}
	r.settle(proto.StatusIdle, b1, b2)
	r.missingFor("b1", bgMissingShellAfter+time.Minute)
	r.missingFor("b2", bgMissingShellAfter+time.Minute)
	s := r.settle(proto.StatusIdle, b1, b2)
	if len(s.Background) != 0 || s.BackgroundWaiting || s.BackgroundStalledSince != 0 {
		t.Fatalf("all gone: background %v waiting %v stalled %v", taskIDs(s.Background), s.BackgroundWaiting, s.BackgroundStalledSince)
	}
	wantIDs(t, "ended", s.BackgroundEnded(), "b1", "b2")
	s = r.settle(proto.StatusIdle, monitor, b1, b2)
	wantIDs(t, "beside a Monitor", s.Background, "m1")
}

// Every background command has its shell: none is gone, however long the session waits.
func TestGoneCommandsAllAlive(t *testing.T) {
	out := quietOutput(t)
	r := newGoneRig(map[int]string{200: taskDir + "b1.output", 201: taskDir + "b2.output"})
	started := time.Now().Add(-10 * time.Minute)
	b1, b2 := shellTask("b1", started, out), shellTask("b2", started, out)
	r.settle(proto.StatusIdle, b1, b2)
	r.missingFor("b2", time.Hour) // a stale count from before is ended by the shell seen
	for range 3 {
		s := r.settle(proto.StatusIdle, b1, b2)
		wantIDs(t, "running", s.Background, "b1", "b2")
		if len(s.BackgroundEnded()) != 0 {
			t.Fatalf("ended %v", taskIDs(s.BackgroundEnded()))
		}
	}
	if len(r.w.lostAt["s1"]) != 0 {
		t.Fatalf("missing counts %v", r.w.lostAt["s1"])
	}
	// Matched by the output file the tool result named too, when the id alone would not say (a moved command).
	moved := shellTask("bm", started, taskDir+"b2.output")
	r.missingFor("bm", time.Hour)
	wantIDs(t, "by its output file", r.settle(proto.StatusIdle, b1, moved).Background, "b1", "bm")
}

// A shell whose stdout is no task output file (an older Claude Code that pipes it), or cannot be read: nothing tells
// which command it runs, so no command is judged by its shell, as before; the session-wide verdicts still apply.
func TestGoneCommandsUnmatchedShell(t *testing.T) {
	out := quietOutput(t)
	started := time.Now().Add(-10 * time.Minute)
	b1, b2 := shellTask("b1", started, out), shellTask("b2", started, out)
	for name, rig := range map[string]func() *goneRig{
		"a pipe (a Monitor's, an older Claude Code's)": func() *goneRig { return newGoneRig(map[int]string{200: taskDir + "b1.output", 201: ""}) },
		"a file of its own": func() *goneRig {
			return newGoneRig(map[int]string{200: taskDir + "b1.output", 201: "/home/me/w/build.log"})
		},
		"unreadable": func() *goneRig {
			r := newGoneRig(map[int]string{200: taskDir + "b1.output", 201: taskDir + "b2.output"})
			r.hidden[201] = true
			return r
		},
		"no fd lookup here": func() *goneRig {
			r := newGoneRig(map[int]string{200: taskDir + "b1.output"})
			r.w.fd1 = func([]int) map[int]string { return nil }
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := rig()
			b3 := shellTask("b3", started, out)
			r.settle(proto.StatusIdle, b1, b2, b3)
			r.missingFor("b3", time.Hour)
			s := r.settle(proto.StatusIdle, b1, b2, b3)
			wantIDs(t, "running", s.Background, "b1", "b2", "b3")
			if _, pipe := r.shells[201]; pipe && !r.hidden[201] && r.reads != 2 {
				t.Fatalf("a shell read is not read again: %d reads", r.reads)
			}
		})
	}
}

// While a turn runs, a missing shell is not counted: a notification can wait there for the tool under way to end. A
// command started before this claude is gone all the same, at once and with no fd read.
func TestGoneCommandsDuringATurn(t *testing.T) {
	out := quietOutput(t)
	r := newGoneRig(map[int]string{200: taskDir + "b1.output"})
	b1 := shellTask("b1", time.Now().Add(-10*time.Minute), out)
	b2 := shellTask("b2", time.Now().Add(-10*time.Minute), out)
	old := shellTask("b0", time.Now().Add(-5*time.Hour), out)
	r.missingFor("b2", time.Hour)
	s := r.settle(proto.StatusWorking, old, b1, b2)
	wantIDs(t, "running", s.Background, "b1", "b2")
	wantIDs(t, "ended", s.BackgroundEnded(), "b0")
	if r.reads != 0 || len(r.w.lostAt["s1"]) != 0 {
		t.Fatalf("a turn reads no fd (%d) and counts no missing shell (%v)", r.reads, r.w.lostAt["s1"])
	}
	if s = r.settle(proto.StatusBlocked, old, b1, b2); len(s.Background) != 2 {
		t.Fatalf("blocked on a question: %v", taskIDs(s.Background))
	}
}

// A background command or Monitor started before the session's claude process was (the claude was restarted, or the
// machine): no claude can report it any more. Gone at the first look, whatever its shell and the other shells do; the
// margin keeps one started just before.
func TestGoneCommandsStartedBeforeClaude(t *testing.T) {
	out := quietOutput(t)
	r := newGoneRig(map[int]string{200: taskDir + "b1.output"})
	claudeStart := time.Now().Add(-time.Hour)
	old := shellTask("b0", claudeStart.Add(-5*time.Hour), out)
	edge := shellTask("be", claudeStart.Add(-bgStartSlack/2), out)
	monitor := proto.BackgroundTask{ID: "m0", Kind: proto.BackgroundTaskKindMonitor, StartedAt: claudeStart.Add(-2 * time.Hour)}
	live := shellTask("b1", time.Now().Add(-10*time.Minute), out)
	s := r.settle(proto.StatusIdle, old, monitor, edge, live)
	wantIDs(t, "running", s.Background, "be", "b1")
	wantIDs(t, "ended, in end order", s.BackgroundEnded(), "m0", "b0")
	for _, e := range s.BackgroundEnded() {
		if e.EndedAt == nil || e.EndedAt.After(claudeStart.Add(time.Second)) {
			t.Fatalf("%s ended %v, after its claude was replaced at %v", e.ID, e.EndedAt, claudeStart)
		}
	}
	// No start time from the transcript: nothing to compare.
	wantIDs(t, "no start", r.settle(proto.StatusIdle, shellTask("bz", time.Time{}, out), live).Background, "bz", "b1")
}

// No live claude has the session open, or two do: nothing says which process ran which command, so none is judged.
func TestGoneCommandsNeedOneClaude(t *testing.T) {
	out := quietOutput(t)
	old := shellTask("b0", time.Now().Add(-5*time.Hour), out)
	gone := shellTask("b2", time.Now().Add(-10*time.Minute), out)
	for name, claudes := range map[string][]Claude{
		"none":       nil,
		"another's":  {{pid: 100, sessionID: "s2"}},
		"two claude": {{pid: 101, sessionID: "s1"}, {pid: 100, sessionID: "s1"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGoneRig(nil)
			r.claudes = claudes
			r.settle(proto.StatusIdle, old, gone)
			r.missingFor("b2", time.Hour)
			wantIDs(t, "running", r.settle(proto.StatusIdle, old, gone).Background, "b0", "b2")
		})
	}
}

// The ended list stays in end order and as long as the transcript keeps it.
func TestEndGoneKeepsEndedOrder(t *testing.T) {
	at := func(m int) *time.Time { t := time.Now().Add(-time.Duration(m) * time.Minute); return &t }
	var ended []proto.BackgroundTask
	for i := range bgEndedKept {
		ended = append(ended, proto.BackgroundTask{ID: proto.BackgroundTaskID(rune('a' + i)), Kind: proto.BackgroundTaskKindShell,
			Status: proto.BackgroundTaskStatusCompleted, EndedAt: at(60 - i)})
	}
	s := proto.Session{Background: []proto.BackgroundTask{{ID: "x", Kind: proto.BackgroundTaskKindShell}, {ID: "y", Kind: proto.BackgroundTaskKindShell},
		{ID: "old", Kind: proto.BackgroundTaskKindShell}}}
	s.SetBackgroundEnded(ended)
	EndGone(&s, map[proto.BackgroundTaskID]time.Time{"x": at(58).Add(30 * time.Second), "old": *at(3 * 24 * 60)})
	wantIDs(t, "running", s.Background, "y")
	got := s.BackgroundEnded()
	if len(got) != bgEndedKept || got[0].ID != "b" || got[2].ID != "x" || got[len(got)-1].ID != "h" {
		t.Fatalf("ended %v", taskIDs(got))
	}
}

func TestParseLsofNames(t *testing.T) {
	got := parseLsofNames([]byte("p35054\nf1\nn/private/tmp/claude-501/x/tasks/bzf4gh6z4.output\np35586\nf1\nn->0x1f62fedecc846570\np9\nf1\nnpipe\n"))
	if len(got) != 3 || got[35054] != "/private/tmp/claude-501/x/tasks/bzf4gh6z4.output" || got[35586] != "" || got[9] != "" {
		t.Fatalf("%v", got)
	}
}

// The real lookup: a shell whose stdout is a task output file is told by it (Linux /proc, lsof elsewhere).
func TestShellStdoutReadsTaskOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no task shells to read on Windows")
	}
	if runtime.GOOS != "linux" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("no lsof")
		}
	}
	dir := filepath.Join(t.TempDir(), "tasks")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "bq7.output"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.Command("sh", "-c", "sleep 30")
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	got := shellStdout([]int{cmd.Process.Pid, 1 << 30})
	if name := taskOutputName(got[cmd.Process.Pid]); name != "bq7.output" {
		t.Fatalf("stdout %q (%v)", got[cmd.Process.Pid], got)
	}
}
