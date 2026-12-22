//go:build !node_shard || node_agy

package node

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// afterUseClock fixes agyUsageNow at a time the test moves.
type afterUseClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *afterUseClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *afterUseClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func useAfterUseClock(t *testing.T, start time.Time) *afterUseClock {
	t.Helper()
	clock := &afterUseClock{now: start}
	old := agyUsageNow
	agyUsageNow = clock.get
	t.Cleanup(func() { agyUsageNow = old })
	return clock
}

// afterUseProbe answers after-use reads with used percent, or with nothing when used is negative, and counts them.
type afterUseProbe struct {
	mu    sync.Mutex
	used  float64
	reads []string
	read  chan string
}

func useAfterUseProbe(t *testing.T) *afterUseProbe {
	t.Helper()
	p := &afterUseProbe{used: 40, read: make(chan string, 16)}
	old := agyAfterUseProbe
	agyAfterUseProbe = func(_ *Node, _ context.Context, target agyUsageLauncher) proto.UsageNodeAccount {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reads = append(p.reads, target.profileID)
		p.read <- target.profileID
		if p.used < 0 {
			return proto.UsageNodeAccount{}
		}
		reset := time.Now().Add(4 * time.Hour)
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: "antigravity", Name: "Antigravity", SampledAt: time.Now(),
			Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: p.used, ResetsAt: &reset}}}}
	}
	t.Cleanup(func() { agyAfterUseProbe = old })
	return p
}

func (p *afterUseProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reads)
}

func (p *afterUseProbe) answer(used float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used = used
}

func TestAgyAfterUseQueuesEachProfileOnce(t *testing.T) {
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clock := useAfterUseClock(t, start)
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.noteAgyProfileUse("agy@work")
	clock.set(start.Add(agyUsageAfterUseDelay / 2)) // a second use shares the first one's read
	for _, launcher := range []string{"agy@work", "agy", "agy@", "agy@../escape", "claude"} {
		n.noteAgyProfileUse(launcher)
	}
	clock.set(start)
	n.noteAgyProfileUse("agy@home")
	q := n.usageWin.afterUseQueue()
	if got := q.QueuedCount(); got != 2 {
		t.Fatalf("queue count = %d, want 2", got)
	}
	if due, ok := q.QueuedDueAt("agy@work"); !ok || !due.Equal(start.Add(agyUsageAfterUseDelay)) {
		t.Fatalf("agy@work due = %v ok=%v, want %v", due, ok, start.Add(agyUsageAfterUseDelay))
	}
	if due, ok := q.QueuedDueAt("agy@home"); !ok || !due.Equal(start.Add(agyUsageAfterUseDelay)) {
		t.Fatalf("agy@home due = %v ok=%v, want %v", due, ok, start.Add(agyUsageAfterUseDelay))
	}
	st := &n.usageWin
	if launcher, wait, ok := st.takeAgyAfterUse(start); launcher != "" || wait != agyUsageAfterUseDelay || !ok {
		t.Fatalf("before the delay: %q %v %t", launcher, wait, ok)
	}
	var taken []string
	for {
		launcher, _, ok := st.takeAgyAfterUse(start.Add(agyUsageAfterUseDelay))
		if !ok {
			break
		}
		taken = append(taken, launcher)
	}
	if !slices.Equal(taken, []string{"agy@home", "agy@work"}) {
		t.Fatalf("taken %v", taken)
	}
	n.setUsageWindows(false)
	n.noteAgyProfileUse("agy@work")
	if got := n.usageWin.afterUseQueue().QueuedCount(); got != 0 {
		t.Fatalf("queued while usage windows are off: %d", got)
	}
}

func TestAgyAfterUseReadKeepsTheGapAndTheBackoff(t *testing.T) {
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	clock := useAfterUseClock(t, start)
	probe := useAfterUseProbe(t)
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	st := &n.usageWin
	sample := func() float64 {
		st.mu.Lock()
		defer st.mu.Unlock()
		a, ok := st.accounts["agy-profile:work"]
		if !ok || len(a.Windows) != 1 || !slices.Equal(a.Launchers, []string{"agy@work"}) || a.SourceKey != "agy-profile:work" {
			return -1
		}
		return a.Windows[0].UsedPercent
	}
	steps := []struct {
		name   string
		at     time.Duration
		answer float64
		reads  int
		used   float64
	}{
		{"an account never read is read", 0, 40, 1, 40},
		{"a read a minute later waits for the gap", time.Minute, 50, 1, 40},
		{"after the gap it is read again", agyUsageAfterUseGap, 91, 2, 91},
		{"a failed read keeps the last sample", 2 * agyUsageAfterUseGap, -1, 3, 91},
		{"no read during the error backoff", 2*agyUsageAfterUseGap + agyUsageErrorBackoff - time.Second, 20, 3, 91},
		{"the backoff over, it is read", 2*agyUsageAfterUseGap + agyUsageErrorBackoff, 20, 4, 20},
	}
	for _, step := range steps {
		clock.set(start.Add(step.at))
		probe.answer(step.answer)
		n.readAgyProfileAfterUse(t.Context(), "agy@work")
		if got := probe.count(); got != step.reads {
			t.Fatalf("%s: %d reads, want %d", step.name, got, step.reads)
		}
		if got := sample(); got != step.used {
			t.Fatalf("%s: sample %v, want %v", step.name, got, step.used)
		}
	}
	st.mu.Lock()
	next := st.agyProbes["agy@work"]
	st.mu.Unlock()
	if want := start.Add(2*agyUsageAfterUseGap + agyUsageErrorBackoff + agyUsageMinInterval); next.failed || !next.next.Equal(want) {
		t.Fatalf("next scheduled read %+v, want %v", next, want)
	}

	clock.set(start.Add(24 * time.Hour))
	st.mu.Lock()
	st.cancel = func() {} // a polling round is running
	st.mu.Unlock()
	n.readAgyProfileAfterUse(t.Context(), "agy@work")
	st.mu.Lock()
	st.cancel = nil
	st.mu.Unlock()
	n.setUsageWindows(false)
	n.readAgyProfileAfterUse(t.Context(), "agy@work")
	n.readAgyProfileAfterUse(t.Context(), "agy@../escape")
	if got := probe.count(); got != 4 {
		t.Fatalf("read during a polling round, while off, or for a bad id: %d reads", got)
	}
}

func TestAgyAfterUseFollowsProfileTurnEnds(t *testing.T) {
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	useAfterUseClock(t, start)
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	h := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}
	other := &runtimeConn{hello: runtimeHello{Runtime: "agy-second", Agent: agyAgent}}
	row := func(id, launcher, status string) proto.Session {
		return proto.Session{SessionID: id, Launcher: launcher, Agent: agyAgent, Status: status}
	}
	queued := func() []string {
		n.usageWin.mu.Lock()
		defer n.usageWin.mu.Unlock()
		out := n.usageWin.afterUseQueue().QueuedLaunchers()
		slices.Sort(out)
		return out
	}
	n.noteAgyProfileTurns(h, []proto.Session{
		row("s1", "agy@work", proto.StatusWorking),
		row("s2", "agy", proto.StatusWorking),
		row("s3", "agy@home", proto.StatusWorking),
		row("s4", "agy@idle", proto.StatusIdle),
	})
	n.noteAgyProfileTurns(other, []proto.Session{row("s5", "agy@spare", proto.StatusWorking)})
	if got := queued(); len(got) != 0 {
		t.Fatalf("queued while working: %v", got)
	}
	n.noteAgyProfileTurns(h, []proto.Session{
		row("s1", "agy@work", proto.StatusIdle),
		row("s2", "agy", proto.StatusIdle),
		row("s4", "agy@idle", proto.StatusIdle),
	})
	if got := queued(); !slices.Equal(got, []string{"agy@home", "agy@work"}) {
		t.Fatalf("queued after the turns ended: %v", got)
	}
	n.noteAgyProfileTurns(&runtimeConn{hello: runtimeHello{Runtime: "pi", Agent: "pi"}}, nil)
	n.noteAgyProfileTurns(other, []proto.Session{row("s5", "agy@spare", proto.StatusIdle)})
	if got := queued(); !slices.Equal(got, []string{"agy@home", "agy@spare", "agy@work"}) {
		t.Fatalf("another runtime's turn: %v", got)
	}
}

func TestAgyAfterUseRunsOneReadPerUseBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := useAfterUseProbe(t)
		n := &Node{home: t.TempDir(), dir: t.TempDir()}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			n.runAgyAfterUse(ctx)
		}()
		used := time.Now()
		n.noteAgyProfileUse("agy@work")
		n.noteAgyProfileUse("agy@work")
		if id := <-probe.read; id != "work" {
			t.Fatalf("read %q", id)
		}
		if waited := time.Since(used); waited != agyUsageAfterUseDelay {
			t.Fatalf("read %v after the use, want %v", waited, agyUsageAfterUseDelay)
		}
		n.noteAgyProfileUse("agy@work") // a use right after the read: queued, then skipped for the gap
		<-time.After(3 * agyUsageAfterUseDelay)
		synctest.Wait()
		cancel()
		<-done
		n.usageWin.mu.Lock()
		queued := n.usageWin.afterUseQueue().QueuedCount()
		n.usageWin.mu.Unlock()
		if got := probe.count(); got != 1 || queued != 0 {
			t.Fatalf("verdict: %d reads and %d still queued, want 1 and 0", got, queued)
		}
	})
}

// The two places a profile account is used queue its read: a runtime's session list in which its turn ended, and a
// model request on it.
func TestAgyAfterUseIsQueuedWhereProfilesAreUsed(t *testing.T) {
	useAfterUseClock(t, time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))
	n, _ := testNode(t)
	h := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}
	n.publishRuntimeList(h, nil, []proto.Session{{SessionID: "s1", Launcher: "agy@work", Agent: agyAgent, Status: proto.StatusWorking}}, nil, nil, nil)
	n.publishRuntimeList(h, nil, []proto.Session{{SessionID: "s1", Launcher: "agy@work", Agent: agyAgent, Status: proto.StatusIdle}}, nil, nil, nil)
	_, _ = n.RunAgyModel(t.Context(), proto.ModelRunParams{Launcher: "agy@missing", Prompt: "hi"}, false, context.DeadlineExceeded)
	n.usageWin.mu.Lock()
	defer n.usageWin.mu.Unlock()
	q := n.usageWin.afterUseQueue()
	if _, ok := q.QueuedDueAt("agy@work"); !ok {
		t.Errorf("a profile turn that ended queued no read: %v", q.QueuedLaunchers())
	}
	if _, ok := q.QueuedDueAt("agy@missing"); !ok {
		t.Errorf("a profile model request queued no read: %v", q.QueuedLaunchers())
	}
}
