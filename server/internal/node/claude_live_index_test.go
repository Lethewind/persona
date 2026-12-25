//go:build !node_shard || node_claude

package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestClaudeDiscoveryMemoizesFoundRootResolution(t *testing.T) {
	home := t.TempDir()
	usageTempRootsAre(t, home)
	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	var roots []string
	byPID := map[int]string{}
	for i := range 8 {
		r := filepath.Join(home, "cfg-"+strconv.Itoa(i))
		if err := os.MkdirAll(r, 0o700); err != nil {
			t.Fatal(err)
		}
		roots, byPID[1000+i] = append(roots, r), r
	}
	n.cdirs.mu.Lock()
	n.cdirs.found, n.cdirs.byPID, n.cdirs.scanned, n.cdirs.scanComplete = roots, byPID, time.Now(), true
	n.cdirs.mu.Unlock()
	calls := map[string]int{}
	_ = n.discoverClaudeDirState(func(dir string) (string, error) { calls[dir]++; return filepath.EvalSymlinks(dir) })
	for _, r := range roots {
		if calls[r] != 1 {
			t.Fatalf("root %s resolved %d times in one discovery pass, want 1", r, calls[r])
		}
	}
}

func TestSessionListIdleClaudeSharesListPass(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	usageTempRootsAre(t, home)
	n := &Node{
		home: home, dir: t.TempDir(), files: map[string]*transcript.File{}, paths: map[string]string{},
		pathsAt: map[string]time.Time{}, agents: map[string]host.Agent{}, panes: map[string]string{},
		metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}, panePIDs: map[string]panePID{},
		modes: map[string]sessionModes{}, driving: map[string]bool{}, cdirs: newClaudeDirs(),
		hooks: newHookTurns(), runtimes: newRuntimeRegistry(), state: &stateFile{Sessions: map[string]sessionState{}},
	}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	var roots []string
	byPID := map[int]string{}
	for i := range 6 {
		r := filepath.Join(home, "cfg-"+strconv.Itoa(i))
		if err := os.MkdirAll(filepath.Join(r, "projects", "-p"), 0o700); err != nil {
			t.Fatal(err)
		}
		roots, byPID[2000+i] = append(roots, r), r
		sid := "11111111-1111-4111-8111-00000000000" + strconv.Itoa(i)
		n.agents[sid] = host.Agent{PaneID: "herdr:p" + strconv.Itoa(i), Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: r}
	}
	n.cdirs.mu.Lock()
	n.cdirs.found, n.cdirs.byPID, n.cdirs.scanned, n.cdirs.scanComplete = roots, byPID, time.Now(), true
	n.cdirs.mu.Unlock()
	_ = n.sessionListIn(context.Background(), false, n.newPollListPass()) // warm offline cache
	var probes atomic.Int64
	n.dirProbes.SetEval(func(d string) (string, bool) { probes.Add(1); return localpath.ProbeDirectory(d) })
	n.projectGlobs.Store(0)
	_ = n.sessionListIn(context.Background(), false, n.newPollListPass())
	if got := n.projectGlobs.Load(); got != 0 || probes.Load() > 16 {
		t.Fatalf("warm sessionListIn projectGlobs=%d probes=%d, want 0 and <=16", got, probes.Load())
	}
}

func TestClaudeSessionFileIndexAndSessionOfPIDCache(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "unused-temp"))
	root := filepath.Join(t.TempDir(), "cfg")
	old := time.Now().Add(-10 * time.Second)
	sf := writeFanoutSession(t, root, 4444, "sess-4444", old)
	_ = os.Chtimes(filepath.Dir(sf), old, old)
	n, _ := fanoutTestNode(t, root)
	if got := n.sessionOfPID("herdr:p1", 4444); got != "sess-4444" {
		t.Fatalf("sessionOfPID = %q, want sess-4444", got)
	}
	if got := n.claudeSessionFile(999999); got != filepath.Join(n.defaultClaudeDir(), "sessions", "999999.json") {
		t.Fatalf("unknown pid fallback = %q", got)
	}
}
