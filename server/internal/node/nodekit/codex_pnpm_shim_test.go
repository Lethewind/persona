//go:build !windows

package nodekit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// pnpmShim lays out what `pnpm add -g @openai/codex` leaves: the shim the named pnpm wrote (testdata/codex_wrappers)
// in dir, and the codex.js it runs, here the fake CLI. Both paths are returned.
func pnpmShim(t *testing.T, dir, name string) (shim, script string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", name))
	if err != nil {
		t.Fatal(err)
	}
	rel := regexp.MustCompile(`(\.\./)?global/[^'"]*/node_modules/@openai/codex/bin/codex\.js`).FindString(string(body))
	shim, script = filepath.Join(dir, "codex"), filepath.Join(dir, rel)
	for path, text := range map[string]string{shim: string(body), script: fakeCodexCLI} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return shim, script
}

func TestPnpmCodexTargetReadsRealShims(t *testing.T) {
	for _, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), name)
		if got := nodekit.PnpmCodexTarget(shim); got != script {
			t.Errorf("%s: PnpmCodexTarget = %q, want %q", name, got, script)
		}
	}
	// Without NODE_PATH, as pnpm writes it with extend-node-path=false.
	shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-10.sh")
	body, _ := os.ReadFile(shim)
	short := regexp.MustCompile(`(?s)if \[ -z "\$NODE_PATH".*?\nfi\n`).ReplaceAllString(string(body), "")
	if err := os.WriteFile(shim, []byte(short), 0o700); err != nil || strings.Contains(short, "NODE_PATH") {
		t.Fatal(err, short)
	}
	if got := nodekit.PnpmCodexTarget(shim); got != script {
		t.Errorf("no NODE_PATH: PnpmCodexTarget = %q, want %q", got, script)
	}
}

// One change to a real shim, and it is an unknown script again.
func TestPnpmCodexTargetRefusesAnythingElse(t *testing.T) {
	const run = `/bin/codex.js" "$@"`
	for name, edit := range map[string]func(string) string{
		"argument before": func(s string) string { return strings.ReplaceAll(s, run, `/bin/codex.js" --search "$@"`) },
		"remote in one branch": func(s string) string {
			return strings.Replace(s, run, `/bin/codex.js" --remote ws://example.invalid "$@"`, 1)
		},
		"argument after":     func(s string) string { return strings.ReplaceAll(s, run, run+` "$X"`) },
		"unquoted arguments": func(s string) string { return strings.ReplaceAll(s, run, `/bin/codex.js" $@`) },
		"node option":        func(s string) string { return strings.ReplaceAll(s, "exec node  ", "exec node --require ./x.js ") },
		"another node":       func(s string) string { return strings.ReplaceAll(s, "exec node  ", "exec /opt/node ") },
		"another script":     func(s string) string { return strings.Replace(s, run, `/bin/other.js" "$@"`, 1) },
		"environment":        func(s string) string { return strings.Replace(s, "\nbasedir=", "\nexport CODEX_HOME=/x\nbasedir=", 1) },
		"plain assignment":   func(s string) string { return strings.Replace(s, "\nbasedir=", "\nCODEX_HOME=/x\nbasedir=", 1) },
		"for the call":       func(s string) string { return strings.ReplaceAll(s, "  exec ", "  CODEX_HOME=/x exec ") },
		"PATH":               func(s string) string { return strings.Replace(s, "\nbasedir=", "\nPATH=/x\nbasedir=", 1) },
		"fixed folder":       func(s string) string { return strings.Replace(s, "\nif [ -x", "\nbasedir=/x\nif [ -x", 1) },
		"env file":           func(s string) string { return strings.Replace(s, "\nbasedir=", "\n. ~/.env\nbasedir=", 1) },
		"command before":     func(s string) string { return strings.Replace(s, "\nbasedir=", "\ntouch x\nbasedir=", 1) },
		"command through": func(s string) string {
			return strings.Replace(s, "\nbasedir=", "\ncommand codex --remote x\nbasedir=", 1)
		},
		"command after":    func(s string) string { return s + "touch x\n" },
		"writes a file":    func(s string) string { return strings.Replace(s, "\nbasedir=", "\necho x > y\nbasedir=", 1) },
		"another variable": func(s string) string { return strings.Replace(s, "\nbasedir=", "\nbasedir=$HOME\nbasedir=", 1) },
		"function":         func(s string) string { return strings.Replace(s, "\nbasedir=", "\necho() { codex; }\nbasedir=", 1) },
		"another shell":    func(s string) string { return strings.Replace(s, "#!/bin/sh", "#!/bin/bash", 1) },
		"no final else": func(s string) string {
			return regexp.MustCompile(`(?s)\nelse\n  exec node.*`).ReplaceAllString(s, "\nfi\n")
		},
		"two commands together": func(s string) string { return strings.Replace(s, "\n  exec node", "\n  echo x\n  exec node", 1) },
	} {
		shim, _ := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-10.sh")
		body, err := os.ReadFile(shim)
		if err != nil {
			t.Fatal(err)
		}
		edited := edit(string(body))
		if edited == string(body) {
			t.Fatalf("%s: the edit changed nothing", name)
		}
		if err := os.WriteFile(shim, []byte(edited), 0o700); err != nil {
			t.Fatal(err)
		}
		if got := nodekit.PnpmCodexTarget(shim); got != "" {
			t.Errorf("%s: PnpmCodexTarget = %q", name, got)
		}
	}

	shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-12.sh")
	if err := os.Chmod(script, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := nodekit.PnpmCodexTarget(shim); got != "" {
		t.Errorf("codex.js not executable: %q", got)
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if got := nodekit.PnpmCodexTarget(shim); got != "" {
		t.Errorf("codex.js not there: %q", got)
	}
}

// With only a pnpm install, the four things that need a Codex the node has checked run the shim's codex.js itself:
// a read-only start, archiving, going on with a thread Persona did not start, and model.run.
func TestPnpmOnlyCodexRunsItsOwnScriptDirectly(t *testing.T) {
	for i, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
			started := fmt.Sprintf("019c1c00-0000-7000-8000-00000000d%d01", i+1)
			outside := fmt.Sprintf("019c1c00-0000-7000-8000-00000000d%d02", i+1)
			home := t.TempDir()
			proj, codexHome := filepath.Join(home, "proj"), filepath.Join(home, ".codex")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			shim, script := pnpmShim(t, filepath.Join(home, ".local", "share", "pnpm"), name)
			path := filepath.Dir(shim) + ":/usr/bin:/bin"
			writeShellRCs(t, home, "export PATH=\""+path+"\"\n")
			t.Setenv("PATH", path)
			runLog := filepath.Join(home, "run.log")
			t.Setenv("FAKE_CODEX_LOG", runLog)
			pnpmTestRollout(t, codexHome, proj, outside)

			fh := startTestFakeHerdr(t, proj, started)
			fh.onStart = func([]string) { pnpmTestRollout(t, codexHome, proj, started) }
			peer, _ := startCodexWrapperNodePeer(t, home)
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			var out map[string]any
			if err := peer.Call(ctx, "node.configure", map[string]any{
				"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
				"herdr_autostart": false,
			}, &out); err != nil {
				t.Fatal(err)
			}
			if row := callLaunchersList(t, peer)["codex"]; row.Name != "codex" || row.ReadonlyUnsupported {
				t.Errorf("codex row = %+v, want one that takes read-only", row)
			}
			lastStart := func() []string {
				fh.mu.Lock()
				defer fh.mu.Unlock()
				if len(fh.startArgvs) == 0 {
					return []string{""}
				}
				return slices.Clone(fh.startArgvs[len(fh.startArgvs)-1])
			}

			if err := peer.Call(ctx, "session.start", map[string]any{"cwd": proj, "launcher": "codex", "permission_mode": "plan"}, &out); err != nil {
				t.Errorf("read-only start: %v", err)
			} else if argv := lastStart(); argv[0] != script || !slices.Contains(argv, `sandbox_mode="read-only"`) {
				t.Errorf("read-only start ran %q, want %s with the read-only sandbox", argv, script)
			}

			var ran proto.ModelRunAnswer
			if err := peer.Call(ctx, "model.run", map[string]any{"launcher": "codex", "prompt": "hello", "purpose": "test"}, &ran); err != nil {
				t.Errorf("model.run: %v", err)
			} else if log, _ := os.ReadFile(runLog); !strings.Contains(string(log), "ARGS=") {
				t.Errorf("model.run did not reach the Codex behind the shim: %q", log)
			}

			for _, call := range []string{"session.archive", "session.unarchive"} {
				var done struct{ Native, Via string }
				if err := peer.Call(ctx, call, map[string]any{"session_id": outside}, &done); err != nil || done.Native != "done" || done.Via != "cli" {
					t.Errorf("%s = %+v, %v", call, done, err)
				}
			}

			if err := peer.Call(ctx, "session.start", map[string]any{"resume_session_id": outside, "launcher": "codex"}, &out); err != nil {
				t.Errorf("resume of a thread started elsewhere: %v", err)
			} else if argv := lastStart(); argv[0] != script || !slices.Contains(argv, outside) {
				t.Errorf("resume ran %q, want %s", argv, script)
			}
		})
	}
}

func pnpmTestRollout(t *testing.T, codexHome, cwd, thread string) {
	t.Helper()
	at := time.Now().UTC()
	dir := filepath.Join(codexHome, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Error(err)
		return
	}
	var body []byte
	for _, line := range []map[string]any{
		{"timestamp": at.Format(time.RFC3339Nano), "type": "session_meta",
			"payload": map[string]any{"id": thread, "cwd": cwd, "originator": "codex-tui", "source": "cli", "cli_version": "0.180.0"}},
		{"timestamp": at.Format(time.RFC3339Nano), "type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "hello"}},
	} {
		b, _ := json.Marshal(line)
		body = append(append(body, b...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), body, 0o600); err != nil {
		t.Error(err)
	}
}
