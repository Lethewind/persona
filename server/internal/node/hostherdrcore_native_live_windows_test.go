//go:build !node_shard || node_host

package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// Explicit opt-in only: real CLI credentials, model calls, and an owned core.
// No default-instance mutation, no Persona service, no profile edits.
func TestHerdrCoreNativeLive(t *testing.T) {
	if os.Getenv("PERSONA_TEST_HERDR_NATIVE") != "1" {
		t.Skip("set PERSONA_TEST_HERDR_NATIVE=1 and HC_BIN / PERSONA_TEST_BIN")
	}
	hcBin, bin := os.Getenv("HC_BIN"), os.Getenv("PERSONA_TEST_BIN")
	if hcBin == "" || bin == "" {
		t.Fatal("HC_BIN and PERSONA_TEST_BIN are required")
	}
	dir, err := os.MkdirTemp("", "persona-hc-live-")
	if err != nil {
		t.Fatal(err)
	}
	session := "persona-test-" + newUUID()
	pipe := `\\.\pipe\herdr-core-` + os.Getenv("USERNAME") + "-" + session + ".sock"
	t.Setenv("HC_SESSION", session)
	t.Setenv("HC_SOCKET", pipe)
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "runtime"))
	cli := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, hcBin, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hc %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	cli("server", "start")
	t.Cleanup(func() { t.Logf("owned core stopped: %s", cli("server", "stop")) })
	c := &herdrcore.Client{Socket: pipe}
	h := newHerdrCoreHost(c)
	home, _ := os.UserHomeDir()
	n := &Node{dir: dir, home: home, bin: bin}
	t.Logf("owned session=%s pipe=%s", session, pipe)
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
			defer cancel()
			cwd := filepath.Join(dir, agent)
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			command := "claude --session-id " + newUUID()
			if agent == "codex" {
				file := filepath.Join(cwd, "start.json")
				data, _ := json.Marshal(codexStartFile{Argv: []string{"codex", "--no-alt-screen"}, Prompt: "Reply exactly ok", Dir: cwd})
				if err := os.WriteFile(file, data, 0o600); err != nil {
					t.Fatal(err)
				}
				command = shellQuote(bin) + " codex-start " + shellQuote(file)
			}
			ctx, err := n.prepareHerdrCoreProgram(ctx, h, command, "")
			if err != nil {
				t.Fatal(err)
			}
			created, err := h.CreateSpaceEnv(ctx, cwd, "isolated live check", startShellEnv)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := h.Close(context.Background(), created.Pane, "", ""); err != nil {
					t.Error(err)
				}
			})
			t.Logf("terminal=%s argv=%q", created.Pane.ID, herdrCoreProgramIn(ctx).Argv())
			// The existing startup-dialog matcher only answers recognized trust dialogs.
			// No arbitrary permissions, commands, or key sequences are sent.
			ready := false
			for i := 0; i < 8; i++ {
				match := "❯"
				if agent == "codex" {
					match = "ok"
				}
				wait := cli("wait", created.Pane.ID, "--output", match, "--timeout", "8")
				text, err := c.Read(ctx, created.Pane.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("startup wait=%s\nscreen=%s", wait, text)
				keys := codexstart.DialogKeys(text)
				if agent == "claude" {
					_, keys = matchStartDialog(claudeStartDialogs, text, startDialogPolicy{})
				}
				if strings.Contains(text, "trust") && keys != nil {
					changeCtx, stop := context.WithTimeout(ctx, 10*time.Second)
					started, changed := make(chan struct{}), make(chan struct{}, 1)
					go func() {
						_ = c.Subscribe(changeCtx, func() { close(started) }, func(ev herdrcore.Event) {
							if ev.Terminal == created.Pane.ID && ev.Type == "status" {
								select {
								case changed <- struct{}{}:
								default:
								}
							}
						})
					}()
					select {
					case <-started:
					case <-changeCtx.Done():
					}
					if err := h.SendKeys(ctx, created.Pane, keys...); err != nil {
						stop()
						t.Fatal(err)
					}
					select {
					case <-changed:
					case <-changeCtx.Done():
					}
					stop()
					continue
				}
				if agent == "claude" && (strings.Contains(text, "❯") || strings.Contains(text, "> ")) {
					ready = true
					break
				}
				if agent == "codex" && regexp.MustCompile(`(?m)^\s*[●•]?\s*ok\s*$`).MatchString(text) {
					ready = true
					break
				}
			}
			if !ready {
				t.Fatal("agent did not become ready / answer first prompt")
			}
			// A single hc invocation retains its send receipt while waiting. Matching
			// output alone could stop on the echoed prompt before the model replies.
			replies := []string{"ok"}
			if agent == "claude" {
				replies = append(replies, "ready")
			}
			for turn, reply := range replies {
				wait := cli("send", "--wait", created.Pane.ID, "Reply exactly "+reply)
				text, err := c.Read(ctx, created.Pane.ID, 30)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("turn %d expected=%s wait=%s\nscreen=%s", turn+1, reply, wait, text)
				if !regexp.MustCompile(`(?m)^\s*[●•]?\s*` + regexp.QuoteMeta(reply) + `\s*$`).MatchString(text) {
					t.Fatalf("no %s reply", reply)
				}
			}
			if err := h.Close(ctx, created.Pane, "", ""); err != nil {
				t.Fatal(err)
			}
			term, err := c.Get(ctx, created.Pane.ID)
			if err != nil || term.State != "finished" {
				t.Fatalf("close state=%+v err=%v", term, err)
			}
			t.Log("closed: finished")
		})
	}
}
