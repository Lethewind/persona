//go:build !node_shard || node_agy

package node

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// stubAgyPaneRoots answers the pane scan with roots and counts the panes it was asked about.
func stubAgyPaneRoots(t *testing.T, roots map[string][]string) *[]string {
	t.Helper()
	var asked []string
	prev := agyPaneRoots
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		asked = append(asked, pane)
		return roots[pane]
	}
	t.Cleanup(func() { agyPaneRoots = prev })
	return &asked
}

func stubAgyRootsClock(t *testing.T, at *time.Time) {
	t.Helper()
	prev := agyRootsNow
	agyRootsNow = func() time.Time { return *at }
	t.Cleanup(func() { agyRootsNow = prev })
}

const agyRootsUser = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Hello from another account"}` + "\n" +
	`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Answered there."}` + "\n"

// A conversation in the default data directory is read there, and no pane process is read for it (#17097).
func TestAgyRootForDefaultNeedsNoScan(t *testing.T) {
	n, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	agyTestFile(t, n.agyDataRoot(), agyTestID, agyRootsUser)
	seedAgents(t, n, herdr, agyTestAgent(agyTestPane, home, agyTestID))
	asked := stubAgyPaneRoots(t, nil)

	if got := n.agyRootFor(agyTestID); got != n.agyDataRoot() {
		t.Fatalf("agyRootFor = %q, want the default %q", got, n.agyDataRoot())
	}
	if len(*asked) != 0 {
		t.Fatalf("a conversation in the default directory read pane processes: %v", *asked)
	}
}

// An agy started by a launcher that gives each account its own HOME keeps its conversation under that HOME: the node
// finds the directory through the pane's processes and shows the conversation on the Agent page (#17097).
func TestAgyRootForAnotherAccountsDirectory(t *testing.T) {
	n, herdr, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	agyTestFile(t, other, agyTestID, agyRootsUser)
	// The stubs go in before the agent is seeded: listing the sessions already binds the pane, which scans.
	asked := stubAgyPaneRoots(t, map[string][]string{agyTestPane: {other}})
	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	stubAgyRootsClock(t, &at)
	seedAgents(t, n, herdr, agyTestAgent(agyTestPane, home, agyTestID))

	if got := n.agyRootFor(agyTestID); got != other {
		t.Fatalf("agyRootFor = %q, want the account's directory %q", got, other)
	}
	if strings.Join(*asked, ",") != agyTestPane {
		t.Fatalf("panes read: %v, want only the pane whose conversation was not found", *asked)
	}
	if got := n.agyRootKnownFor(agyTestID); got != other {
		t.Fatalf("agyRootKnownFor after the scan = %q, want %q", got, other)
	}

	items, _ := agyTestItems(t, n, agyTestRow, nil)
	var texts []string
	for _, it := range items {
		texts = append(texts, it.Text)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "Hello from another account") || !strings.Contains(joined, "Answered there.") {
		t.Fatalf("the Agent page does not show the other directory's transcript: %q", joined)
	}
	if items[0].Role != "user" {
		t.Fatalf("first item %+v, want the user's message", items[0])
	}
}

// The environment names the directory: ANTIGRAVITY_CLI_CONFIG_DIR first, else HOME's default (#17097).
func TestAgyRootOfEnvironment(t *testing.T) {
	for _, c := range []struct{ env, want string }{
		{"PATH=/bin\x00HOME=/home/u/profiles/a2\x00", "/home/u/profiles/a2/.gemini/antigravity-cli"},
		{"HOME=/home/u\x00ANTIGRAVITY_CLI_CONFIG_DIR=/data/agy-2\x00", "/data/agy-2"},
		{"PATH=/bin\x00", ""},
	} {
		if got := agyRootOfEnv([]byte(c.env)); got != c.want {
			t.Errorf("agyRootOfEnv(%q) = %q, want %q", c.env, got, c.want)
		}
	}
}

func setAgyHostAgents(n *Node, agents ...host.Agent) {
	n.mu.Lock()
	if n.hostAgents == nil {
		n.hostAgents = map[string][]host.Agent{}
	}
	n.hostAgents[host.Herdr] = agents
	n.mu.Unlock()
}

func agyRootHostAgent(pane, cwd, conv string) host.Agent {
	a := agyRow(pane, conv)
	a.Cwd = cwd
	return a
}

func TestAgyRootForCoalescesConcurrentScans(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	agyTestFile(t, other, agyTestID, agyRootsUser)
	setAgyHostAgents(n, agyRootHostAgent(agyTestPane, home, agyTestID))

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	stubAgyRootsClock(t, &at)

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	prev := agyPaneRoots
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		if pane == agyTestPane {
			return []string{other}
		}
		return nil
	}
	t.Cleanup(func() { agyPaneRoots = prev })

	firstDone := make(chan string, 1)
	go func() { firstDone <- n.agyRootFor(agyTestID) }()
	<-started

	secondDone := make(chan string, 1)
	go func() { secondDone <- n.agyRootFor(agyTestID) }()

	timer := time.NewTimer(30 * time.Millisecond)
	defer timer.Stop()
	select {
	case got := <-secondDone:
		close(release)
		<-firstDone
		t.Fatalf("overlapping agyRootFor returned early while initial scan was in flight: %q", got)
	case <-timer.C:
	}

	close(release)
	got1 := <-firstDone
	got2 := <-secondDone
	if calls.Load() != 1 {
		t.Fatalf("agyPaneRoots calls = %d, want 1", calls.Load())
	}
	if got1 != other || got2 != other {
		t.Fatalf("concurrent agyRootFor = (%q, %q), want both %q", got1, got2, other)
	}
}

func TestAgyRootForEmptyPaneListDoesNotBurnRescanCooldown(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	agyTestFile(t, other, agyTestID, agyRootsUser)

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	stubAgyRootsClock(t, &at)
	asked := stubAgyPaneRoots(t, map[string][]string{agyTestPane: {other}})

	// Before any multi-account pane is reported, agyRootFor falls back to default without scanning.
	if got := n.agyRootFor(agyTestID); got != n.agyDataRoot() {
		t.Fatalf("initial agyRootFor = %q, want default %q", got, n.agyDataRoot())
	}
	if len(*asked) != 0 {
		t.Fatalf("unexpected pane scan before pane existed: %v", *asked)
	}

	// One second later (well inside agyRootsRescan), the pane appears and must be discovered immediately.
	at = at.Add(time.Second)
	setAgyHostAgents(n, agyRootHostAgent(agyTestPane, home, agyTestID))

	if got := n.agyRootFor(agyTestID); got != other {
		t.Fatalf("agyRootFor after pane appeared = %q, want %q", got, other)
	}
	if strings.Join(*asked, ",") != agyTestPane {
		t.Fatalf("asked panes = %v, want [%s]", *asked, agyTestPane)
	}
}

func TestAgyRootForScansNewlyStartedPaneWithinCooldown(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const (
		pane2 = "w1:p2"
		conv2 = "22222222-2222-4222-8222-222222222222"
	)
	other1 := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	other2 := filepath.Join(t.TempDir(), "account-3", ".gemini", "antigravity-cli")
	agyTestFile(t, other1, agyTestID, agyRootsUser)
	agyTestFile(t, other2, conv2, agyRootsUser)

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	stubAgyRootsClock(t, &at)
	asked := stubAgyPaneRoots(t, map[string][]string{
		agyTestPane: {other1},
		pane2:       {other2},
	})

	setAgyHostAgents(n, agyRootHostAgent(agyTestPane, home, agyTestID))
	if got := n.agyRootFor(agyTestID); got != other1 {
		t.Fatalf("first agyRootFor = %q, want %q", got, other1)
	}

	// Five seconds later (inside agyRootsRescan), a second pane starts in another account's root.
	at = at.Add(5 * time.Second)
	setAgyHostAgents(n,
		agyRootHostAgent(agyTestPane, home, agyTestID),
		agyRootHostAgent(pane2, home, conv2),
	)
	if got := n.agyRootFor(conv2); got != other2 {
		t.Fatalf("second agyRootFor = %q, want %q", got, other2)
	}
	if strings.Join(*asked, ",") != agyTestPane+","+pane2 {
		t.Fatalf("asked panes = %v, want [%s %s]", *asked, agyTestPane, pane2)
	}
}

func TestAgyRootForThrottlesRepeatedScansOfSamePane(t *testing.T) {
	n, _, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	stubAgyRootsClock(t, &at)
	asked := stubAgyPaneRoots(t, map[string][]string{agyTestPane: nil})
	setAgyHostAgents(n, agyRootHostAgent(agyTestPane, home, agyTestID))

	if got := n.agyRootFor(agyTestID); got != n.agyDataRoot() {
		t.Fatalf("first agyRootFor = %q, want default %q", got, n.agyDataRoot())
	}
	if len(*asked) != 1 {
		t.Fatalf("first asked = %v, want 1 scan", *asked)
	}

	// Within agyRootsRescan, the same pane must not be rescanned.
	at = at.Add(10 * time.Second)
	if got := n.agyRootFor(agyTestID); got != n.agyDataRoot() {
		t.Fatalf("throttled agyRootFor = %q, want default %q", got, n.agyDataRoot())
	}
	if len(*asked) != 1 {
		t.Fatalf("throttled asked = %v, want still 1 scan", *asked)
	}

	// Once agyRootsRescan elapses, the pane may be rescanned.
	at = at.Add(agyRootsRescan)
	_ = n.agyRootFor(agyTestID)
	if len(*asked) != 2 {
		t.Fatalf("post-cooldown asked = %v, want 2 scans", *asked)
	}
}
