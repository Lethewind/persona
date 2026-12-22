package node

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Universal launcher helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// probedLaunchers answers the launcher probe for these names (agent by name) for the test's length.
func probedLaunchers(t *testing.T, agents map[string]string) {
	t.Helper()
	probeCache.Lock()
	for name, agent := range agents {
		probeCache.at[name], probeCache.got[name] = time.Now(), proto.LauncherDetail{Agent: agent}
	}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		for name := range agents {
			delete(probeCache.at, name)
			delete(probeCache.got, name)
		}
		probeCache.Unlock()
	})
}

func checkRun(t *testing.T, n *Node, params map[string]any) proto.LauncherCheck {
	t.Helper()
	res, err := nodeCall(t, n, "launchers.check", params)
	if err != nil {
		t.Fatal(err)
	}
	var check proto.LauncherCheck
	if err := json.Unmarshal(res, &check); err != nil {
		t.Fatalf("%s: %v", res, err)
	}
	return check
}

// withLauncherSettings is the launcher list's --settings for the test, put back after it.
func withLauncherSettings(t *testing.T, settings map[string]string) {
	t.Helper()
	launcherCache.Lock()
	old, oldAt := launcherCache.settings, launcherCache.at
	launcherCache.settings, launcherCache.at = settings, time.Now()
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.settings, launcherCache.at = old, oldAt
		launcherCache.Unlock()
	})
}

func byName(list []proto.Launcher) map[string]proto.Launcher {
	m := map[string]proto.Launcher{}
	for _, l := range list {
		m[l.Name] = l
	}
	return m
}

// asNode runs script the way the node does (loginShell: `zsh -ic`), with defs as the ~/.zshrc it sources first
// (aliases only expand in a script parsed after they were defined), in a minimal environment: nothing of the test
// runner's leaks into the output, nor what is installed on this machine.
func asNode(t *testing.T, defs, script string) string {
	t.Helper()
	return asNodeIn(t, t.TempDir(), defs, script)
}

// withoutInstalledWorkAgents drops pi, cursor and agy. The launcher script lists them whenever the program is
// installed, and this machine may have one; the assertions here are about the rc file, not those programs.
func withoutInstalledWorkAgents(list []proto.Launcher) []proto.Launcher {
	out := make([]proto.Launcher, 0, len(list))
	for _, l := range list {
		if l.Name == "pi" || l.Name == "cursor" || l.Name == "agy" || l.Name == agyRemoteCLILauncher {
			continue
		}
		out = append(out, l)
	}
	return out
}

// asNodeIn is asNode with dir as the HOME, for a test that puts something in it first.
func asNodeIn(t *testing.T, dir, defs, script string) string {
	t.Helper()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	if err := os.WriteFile(filepath.Join(dir, ".zshrc"), []byte(defs), 0o600); err != nil {
		t.Fatal(err)
	}
	script = strings.ReplaceAll(script, fixedBins, "")
	cmd := exec.CommandContext(context.Background(), zsh, "-ic", script)
	cmd.Env = []string{"HOME=" + dir, "ZDOTDIR=" + dir, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		t.Fatalf("zsh: %v", err)
	}
	return string(out)
}

// listFrom is the node's launcher list for a ~/.zshrc made of defs.
func listFrom(t *testing.T, defs string) []proto.Launcher {
	t.Helper()
	list, _, _, _ := mergeLaunchers(asNode(t, defs, launcherScript))
	return withoutInstalledWorkAgents(list)
}

func saveAndRestoreNodeLauncherState(t *testing.T) {
	t.Helper()
	origPath := os.Getenv("PATH")
	resetExtraPath(origPath)

	launcherCache.Lock()
	oldAt, oldList, oldGen, oldInv := launcherCache.at, launcherCache.list, launcherCache.generation, launcherCache.invalidated
	oldCodex, oldAliases, oldSettings, oldScripts := launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts
	oldFailed, oldRC, oldRCAt, oldRCChecked := launcherCache.failed, launcherCache.rc, launcherCache.rcAt, launcherCache.rcChecked
	launcherCache.Unlock()
	lastPathScan.Lock()
	oldScan := lastPathScan.got
	lastPathScan.Unlock()
	oldScanFn := scanLaunchersFunc

	t.Cleanup(func() {
		scanLaunchersFunc = oldScanFn
		_ = os.Setenv("PATH", origPath)
		extraPath.mu.Lock()
		extraPath.base, extraPath.dirs = nil, nil
		extraPath.mu.Unlock()
		launcherCache.Lock()
		launcherCache.at, launcherCache.list, launcherCache.generation, launcherCache.invalidated = oldAt, oldList, oldGen, oldInv
		launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts = oldCodex, oldAliases, oldSettings, oldScripts
		launcherCache.failed, launcherCache.rc, launcherCache.rcAt, launcherCache.rcChecked = oldFailed, oldRC, oldRCAt, oldRCChecked
		launcherCache.Unlock()
		lastPathScan.Lock()
		lastPathScan.got = oldScan
		lastPathScan.Unlock()
	})
}

func confirmedMissingFlag(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound || len(re.Data) == 0 {
		return false
	}
	var data struct {
		ConfirmedMissing bool `json:"confirmed_missing"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.ConfirmedMissing
}

// knownProbes keeps a start from running a login shell to look at launchers it does not know (codexFunctionLauncher).
func knownProbes(t *testing.T, names ...string) {
	t.Helper()
	probeCache.Lock()
	for _, name := range names {
		probeCache.at[name], probeCache.got[name] = time.Now(), proto.LauncherDetail{Agent: "claude"}
	}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		for _, name := range names {
			delete(probeCache.at, name)
			delete(probeCache.got, name)
		}
		probeCache.Unlock()
	})
}

// withLoginShellConfigDir makes the login shell answer dir as its $CLAUDE_CONFIG_DIR ("" for none; ok false: the
// shell did not answer), without running one.
func withLoginShellConfigDir(t *testing.T, dir string, ok bool) {
	t.Helper()
	old := loginShellConfigDir
	loginShellConfigDir = func(context.Context) (string, bool) { return dir, ok }
	t.Cleanup(func() { loginShellConfigDir = old })
}
