//go:build !node_shard || node_runtime

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelProbeVerifiesForwardingAfterEnvironmentUnset(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	definitions := `clearing() { unset ANTHROPIC_MODEL; command claude "$@" }
not_forwarding() { command claude }
fixed() { command claude --model fixed-model "$@" }
fixed_same() { command claude --model requested-model "$@" }
fixed_same_eq() { command claude --model=requested-model "$@" }
fixed_both() { command claude --model requested-model --model fixed-model "$@" }
`
	for _, tc := range []struct {
		name  string
		valid bool
	}{
		{"clearing", true}, {"not_forwarding", false}, {"fixed", false},
		// It pins the very model asked for and forwards it too: claude sees it twice and runs it (#6205).
		{"fixed_same", true}, {"fixed_same_eq", true},
		{"fixed_both", false}, // one of its own flags names another model
	} {
		out, err := exec.Command(zsh, "-fc", definitions+"\n"+probeScript(tc.name, "--model", "requested-model")).Output()
		if err != nil {
			t.Fatal(err)
		}
		probe, ok := parseProbe(string(out))
		if !ok {
			t.Fatal("probe did not run")
		}
		if err := forwardedModel(probe, "requested-model"); (err == nil) != tc.valid {
			t.Fatalf("%s: %+v %v", tc.name, probe.Args, err)
		}
	}
}

// scriptLauncherHome is a home whose shells define scriptcc as the hub's `ca` is: a function that runs a script of its
// own, which execs the agent by its absolute path (/usr/bin/true stands in for claude: nothing starts). The probe's
// stubs never see it. fixedcc is seen and pins its own model.
func scriptLauncherHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin", "claude-x"), []byte("#!/bin/sh\nexec /usr/bin/true \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defs := "scriptcc() { \"$HOME/bin/claude-x\" \"$@\"; }\nfixedcc() { command claude --model fixed-model \"$@\"; }\n"
	for _, rc := range []string{".zshrc", ".bashrc"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(defs), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	return home
}

// A model check refuses an unobservable launcher; read-only discovery still explains what could not be seen.
func TestModelCheckOfALauncherThroughAScript(t *testing.T) {
	home := scriptLauncherHome(t)
	n, _ := testNode(t)
	n.home = home
	if _, err := n.launcherProbe(context.Background(), "scriptcc"); !errors.Is(err, errProbeUnseen) {
		t.Fatalf("probe: %v", err)
	}
	if agent, err := n.launcherModelCheck(context.Background(), "scriptcc", "m-1"); err == nil || agent != "" || !strings.Contains(err.Error(), "probe did not answer") {
		t.Fatalf("check: %q %v", agent, err)
	}
	if d, _ := n.launcherProbeCached(context.Background(), "scriptcc"); d.Agent != "claude" || !strings.Contains(d.Error, "看不出") {
		t.Fatalf("page %+v", d)
	}
	if _, err := n.launcherModelCheck(context.Background(), "fixedcc", "m-1"); err == nil || !strings.Contains(err.Error(), "固定了模型") {
		t.Fatalf("a pinned model: %v", err)
	}
}

// Discovery may describe an opaque wrapper, but a start cannot assume its agent or profile.
func TestHerdrStartWithAModelThroughAScriptLauncher(t *testing.T) {
	home := scriptLauncherHome(t)
	n, f, nodeHome := herdrNode(t)
	n.home = home
	cwd := mkdir(t, filepath.Join(nodeHome, "proj"))
	if _, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": cwd, "launcher": "scriptcc", "model": "m-1"}); err == nil || !strings.Contains(err.Error(), "probe did not answer") {
		t.Fatalf("unobservable launcher was not refused: %v", err)
	}
	if typed := f.trace("pane.send_input"); len(typed) != 0 {
		t.Fatalf("refused start delivered input: %v", typed)
	}
}
