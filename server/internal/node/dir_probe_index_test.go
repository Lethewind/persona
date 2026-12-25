package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

func blockDirProbeFor(t *testing.T, n *Node, blockedDir string) func() {
	t.Helper()
	n.dirProbes.SetBudget(25*time.Millisecond, 100*time.Millisecond)

	release := make(chan struct{})
	var once sync.Once
	target := filepath.Clean(blockedDir)
	n.dirProbes.SetEval(func(dir string) (string, bool) {
		clean := filepath.Clean(dir)
		if clean == target || strings.HasPrefix(clean, target+string(filepath.Separator)) {
			<-release
			return "", false
		}
		return localpath.ProbeDirectory(dir)
	})
	unblock := func() {
		once.Do(func() { close(release) })
		n.dirProbes.Wait()
	}
	t.Cleanup(unblock)
	return unblock
}

func TestClaudeDirWalksSkipBlockedConfigDirAndKeepHealthy(t *testing.T) {
	home := t.TempDir()
	healthyClaude := filepath.Join(home, ".claude")
	healthyProjects := filepath.Join(healthyClaude, "projects", "-app")
	if err := os.MkdirAll(healthyProjects, 0o700); err != nil {
		t.Fatal(err)
	}
	healthyTranscript := filepath.Join(healthyProjects, "11111111-1111-4111-8111-111111111111.jsonl")
	if err := os.WriteFile(healthyTranscript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	blockedClaude := filepath.Join(t.TempDir(), "blocked-claude")
	if err := os.MkdirAll(filepath.Join(blockedClaude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home, dir: filepath.Join(home, ".persona"), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { time.Sleep(localpath.ListWait); return nil } // sleep-ok: a process scan longer than the probe budget must not hide healthy directories
	n.cdirs.scanChecked = func() (map[int]procEnv, bool) { return nil, true }
	n.cdirs.mu.Lock()
	n.cdirs.known = []string{blockedClaude}
	n.cdirs.explicit = []string{blockedClaude}
	n.cdirs.explicitKnown = true
	n.cdirs.mu.Unlock()

	_ = blockDirProbeFor(t, n, blockedClaude)

	// existingClaudeDirs, listClaudeDirs, projectTranscripts, usageWindowClaudeDirs, claudeDirActiveSince
	// must all finish promptly and skip the blocked directory while preserving healthyClaude.
	done := make(chan struct{})
	go func() {
		defer close(done)
		dirs := n.existingClaudeDirs()
		if !slices.Contains(dirs, healthyClaude) || slices.Contains(dirs, blockedClaude) {
			t.Errorf("existingClaudeDirs = %v, want healthy only", dirs)
		}
		listed := n.listClaudeDirs()
		if !slices.ContainsFunc(listed, func(d proto.ClaudeDir) bool { return d.Path == healthyClaude }) {
			t.Errorf("listClaudeDirs missed healthy dir: %+v", listed)
		}
		if slices.ContainsFunc(listed, func(d proto.ClaudeDir) bool { return d.Path == blockedClaude }) {
			t.Errorf("listClaudeDirs included blocked dir: %+v", listed)
		}
		transcripts := n.projectTranscripts()
		if !slices.Contains(transcripts, healthyTranscript) {
			t.Errorf("projectTranscripts missed healthy transcript: %v", transcripts)
		}
		usageDirs := n.usageWindowClaudeDirs()
		if !slices.Contains(usageDirs, healthyClaude) || slices.Contains(usageDirs, blockedClaude) {
			t.Errorf("usageWindowClaudeDirs = %v, want healthy only", usageDirs)
		}
		if n.claudeDirActiveSince(blockedClaude, blockedClaude, time.Now().Add(-time.Hour)) {
			t.Errorf("claudeDirActiveSince returned true for blocked dir")
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked Claude config directory stalled directory walks")
	}

	// Subsequent calls skip the already-stalled dir in 0ms.
	start := time.Now()
	_ = n.usageWindowClaudeDirs()
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("second usageWindowClaudeDirs waited %v on already-stalled dir", took)
	}
}

func TestAgyUsagePathsSkipsBlockedExtraRootAndKeepsHealthy(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	defaultRoot := n.agyDataRoot()
	convDir := filepath.Join(defaultRoot, "brain", "conv-healthy", ".system_generated", "logs")
	if err := os.MkdirAll(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	healthyTranscript := filepath.Join(convDir, "transcript.jsonl")
	if err := os.WriteFile(healthyTranscript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	blockedRoot := filepath.Join(t.TempDir(), "blocked-agy")
	if err := os.MkdirAll(filepath.Join(blockedRoot, "brain"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.agyRoots.mu.Lock()
	n.agyRoots.extra = []string{blockedRoot}
	n.agyRoots.mu.Unlock()

	_ = blockDirProbeFor(t, n, blockedRoot)

	done := make(chan []string, 1)
	go func() {
		done <- testSource(n, agyAgent).Paths(time.Now().Add(-time.Hour))
	}()
	select {
	case got := <-done:
		if !slices.Contains(got, healthyTranscript) {
			t.Fatalf("agyUsage.paths missed healthy transcript %q: %v", healthyTranscript, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked Antigravity root stalled agyUsage.paths")
	}
}
