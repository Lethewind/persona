//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherCheckModelOverrideReachesClaude(t *testing.T) {
	fakeClaudeHome(t, `model=""; while [ $# -gt 0 ]; do [ "$1" = --model ] && model=$2; shift; done
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","modelUsage":{"%s":{}}}\n' "$model"
`)
	home := os.Getenv("HOME")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	res, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "claude", "model": "opus"})
	if err != nil {
		t.Fatal(err)
	}
	var check proto.LauncherCheck
	if err := json.Unmarshal(res, &check); err != nil || !check.OK || check.Model != "opus" {
		t.Fatalf("model override did not reach the probe: %s, error=%v", res, err)
	}
}

func TestLauncherCheckRejectsInvalidModel(t *testing.T) {
	n := &Node{}
	res := n.launcherCheck(context.Background(), "claude", "opus; touch /tmp/invalid-model")
	if res.OK || res.Error != "invalid model" {
		t.Fatalf("invalid probe model accepted: %+v", res)
	}
}

func TestLauncherCheckAgyModelRunPurposeExposesIsoHomeWrapperFailure(t *testing.T) {
	skipPOSIXOnWindows(t, "agy wrappers that are POSIX scripts exiting 127 under the isolated HOME")
	// Real agy binary handles both plain `-p` checks and cold model.run `--input-format stream-json`.
	realAgyScript := `#!/bin/sh
if [ "$1" = acp ]; then
  exit 2
fi
for arg in "$@"; do
  if [ "$arg" = "--output-format" ]; then
    printf '{"event":"init","conversation_id":"c-1","init":{"model":"gemini-test"}}\n'
    printf '{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"OK"}}\n'
    exit 0
  fi
done
echo "OK"
`

	t.Run("shell_wrapper_fails_under_model_run_purpose_and_passes_when_fixed", func(t *testing.T) {
		home := fakeModelRunCLIHome(t, "agy", "agy", "exec \"$HOME/.local/lib/antigravity/agy\" \"$@\"\n")
		agyCfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyCfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyCfgDir, "antigravity-oauth-token"), []byte("test-token"), 0o600); err != nil {
			t.Fatal(err)
		}
		realDir := filepath.Join(home, ".local", "lib", "antigravity")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realBin := filepath.Join(realDir, "agy")
		if err := os.WriteFile(realBin, []byte(realAgyScript), 0o755); err != nil {
			t.Fatal(err)
		}

		n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
		t.Cleanup(n.closeAgyModelRunPool)

		// Ordinary interactive check (empty purpose) keeps running under normal HOME and succeeds.
		plainRaw, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "agy"})
		if err != nil {
			t.Fatal(err)
		}
		var plain proto.LauncherCheck
		if err := json.Unmarshal(plainRaw, &plain); err != nil || !plain.OK || plain.Answer != "OK" {
			t.Fatalf("plain interactive check should still pass: %s (err=%v)", plainRaw, err)
		}

		// Background model_run purpose exercises HOME=isoHome and surfaces the wrapper failure.
		bgRaw, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "agy", "purpose": "model_run"})
		if err != nil {
			t.Fatal(err)
		}
		var bg proto.LauncherCheck
		if err := json.Unmarshal(bgRaw, &bg); err != nil {
			t.Fatalf("unmarshal bg check: %v (%s)", err, bgRaw)
		}
		if bg.OK || bg.Agent != agyAgent {
			t.Fatalf("expected model_run check to fail on $HOME wrapper, got %+v", bg)
		}
		for _, want := range []string{"executable not found under isolated HOME", "overrides HOME", "$0"} {
			if !strings.Contains(bg.Error, want) {
				t.Errorf("model_run check error missing %q: %s", want, bg.Error)
			}
		}

		// Fixing the wrapper to use a $0-relative path makes the model_run check pass.
		wrapperPath := filepath.Join(home, "bin", "agy")
		fixedWrapper := "#!/bin/sh\nDIR=$(CDPATH= cd -- \"$(dirname -- \"$0\")/..\" && pwd)\nexec \"$DIR/.local/lib/antigravity/agy\" \"$@\"\n"
		if err := os.WriteFile(wrapperPath, []byte(fixedWrapper), 0o755); err != nil {
			t.Fatal(err)
		}
		fixedRaw, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "agy", "purpose": "model_run"})
		if err != nil {
			t.Fatal(err)
		}
		var fixed proto.LauncherCheck
		if err := json.Unmarshal(fixedRaw, &fixed); err != nil || !fixed.OK || fixed.Answer != "OK" || fixed.Model != "gemini-test" {
			t.Fatalf("fixed wrapper should pass model_run check: %s (err=%v)", fixedRaw, err)
		}
	})

	t.Run("builtin_companion_runtime_does_not_mask_wrapper_failure_for_model_run", func(t *testing.T) {
		home := t.TempDir()
		agyCfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyCfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyCfgDir, "antigravity-oauth-token"), []byte("test-token"), 0o600); err != nil {
			t.Fatal(err)
		}
		wrapper := filepath.Join(home, "agy-wrapper")
		if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$HOME/.local/lib/antigravity/agy\" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		n, _ := runtimeNode(t)
		n.home = home
		t.Cleanup(n.closeAgyModelRunPool)
		const inst = "builtin-probe-wrapper"
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = inst
		n.runtimeHost.agy().bin = wrapper
		n.runtimeHost.agy().mu.Unlock()
		host := dialRuntime(t, n, map[string]any{
			"runtime":  "agy",
			"agent":    "agy",
			"instance": inst,
			"launcher": "agy",
			"caps":     map[string]any{"start": true, "check": true},
		})
		host.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.check" {
				return proto.LauncherCheck{OK: true, Agent: agyAgent, Answer: "runtime-ok"}, nil
			}
			return nil, nil
		}

		// Plain check goes through the companion runtime and reports OK.
		plainRaw, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "agy"})
		if err != nil {
			t.Fatal(err)
		}
		var plain proto.LauncherCheck
		if err := json.Unmarshal(plainRaw, &plain); err != nil || !plain.OK || plain.Answer != "runtime-ok" {
			t.Fatalf("plain check should keep using runtime probe: %s (err=%v)", plainRaw, err)
		}

		// model_run check probes via isolated RunAgyModel and catches the $HOME wrapper failure.
		bgRaw, err := nodeCall(t, n, "launchers.check", map[string]any{"name": "agy", "purpose": "model_run"})
		if err != nil {
			t.Fatal(err)
		}
		var bg proto.LauncherCheck
		if err := json.Unmarshal(bgRaw, &bg); err != nil {
			t.Fatalf("unmarshal bg check: %v (%s)", err, bgRaw)
		}
		if bg.OK || !strings.Contains(bg.Error, "executable not found under isolated HOME") {
			t.Fatalf("expected isolated model_run failure under builtin companion, got %+v", bg)
		}
	})
}

func TestLauncherCheckAgyShellReportsAnsweringModel(t *testing.T) {
	home := fakeModelRunCLIHome(t, "agy-work", "agy", `
case " $* " in
  *" --model gemini-4-neon-high "*) ;;
  *) exit 1 ;;
esac
case " $* " in
  *" --output-format stream-json "*)
    printf '{"event":"init","init":{"model":"%s"}}\n' "$ANSWERING_MODEL"
    echo '{"event":"result","result":{"status":"SUCCESS","response":"OK"}}' ;;
  *) echo OK ;;
esac
`)
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	for _, answering := range []string{"gemini-4-neon-high", "gemini-4-neon-low", ""} {
		t.Setenv("ANSWERING_MODEL", answering)
		check := n.launcherCheck(t.Context(), "agy-work", "gemini-4-neon-high")
		if !check.OK || check.Model != answering || check.Answer != "OK" {
			t.Fatalf("shell probe for High with answering model %q: %+v", answering, check)
		}
	}
}
