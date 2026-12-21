//go:build !node_shard || node_host

package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	winio "github.com/tailscale/go-winio"
)

func nativeFakeHC(t *testing.T) *fakeHC {
	t.Helper()
	f := &fakeHC{sock: `\\.\pipe\persona-hc-test-` + newUUID(), screen: map[string]string{}, on: map[string]func(map[string]any) any{}, subbed: make(chan struct{}, 8), docVer: 1}
	ln, err := winio.ListenPipe(f.sock, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { f.serveConn(c) }(c)
		}
	}()
	return f
}

func TestHerdrCoreNativeProgramTransport(t *testing.T) {
	hc := nativeFakeHC(t)
	h := hcHost(hc)
	dir := t.TempDir()
	n := &Node{dir: dir, home: dir}
	exe := filepath.Join(dir, "native agent.exe")
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hc.doc = appDoc(dir)
	hc.handle("terminal.run", func(p map[string]any) any {
		return map[string]any{"address": "t77", "argv": p["argv"], "cwd": p["cwd"], "state": "live"}
	})
	want := []string{exe, "--settings", "C:\\space & ' quote\\settings.json", "--resume", sidA}
	var quoted []string
	for _, word := range want {
		quoted = append(quoted, powerShellQuote(word))
	}
	ctx, err := n.prepareHerdrCoreProgram(context.Background(), h, localEnvironment("CLAUDE_CONFIG_DIR", dir, "& "+strings.Join(quoted, " ")), sidA)
	if err != nil {
		t.Fatal(err)
	}
	c, err := h.CreateSpaceEnv(ctx, dir, "test", startShellEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.settleShell(ctx, c.Pane.String()); err != nil {
		t.Fatal(err)
	}
	typed, err := n.typeStart(ctx, h, c, "", sidA, "this must never reach a shell", windowsPowerShellPane)
	if err != nil {
		t.Fatal(err)
	}
	typed.done()
	if err := typed.again(ctx); err == nil {
		t.Fatal("replayed native start")
	}
	if calls := hc.trace("terminal.send", "terminal.read", "terminal.keys"); len(calls) != 0 {
		t.Fatalf("shell traffic: %v", calls)
	}
	var got struct {
		Argv     []string          `json:"argv"`
		Env      map[string]string `json:"env"`
		Keep     bool              `json:"keep"`
		NoParent bool              `json:"no_parent"`
		Cwd      string            `json:"cwd"`
	}
	runs := hc.trace("terminal.run")
	if len(runs) != 1 {
		t.Fatal(runs)
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(runs[0], "terminal.run ")), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Argv) != 5 || got.Argv[3] != "-File" || got.Keep || !got.NoParent || got.Cwd != dir {
		t.Fatalf("run: %+v", got)
	}
	for key, value := range map[string]string{"PERSONA_HOME": dir, "PERSONA_AGENT": "1", "PERSONA_HERDR_NATIVE": "1", "TERM_PROGRAM": "ghostty"} {
		if v, ok := got.Env[key]; !ok || v != value {
			t.Errorf("env %s = %q, present %v", key, v, ok)
		}
	}
}

func TestHerdrCoreNativeManagedAndCodexHelper(t *testing.T) {
	h := hcHost(nativeFakeHC(t))
	dir := t.TempDir()
	exe := filepath.Join(dir, "personad.exe")
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{dir: dir, home: dir, bin: exe}
	for _, tail := range [][]string{{"launch", "provider", "--resume", sidA}, {"codex-start", filepath.Join(dir, "start.json")}} {
		cmd := "& " + powerShellQuote(exe)
		for _, arg := range tail {
			cmd += " " + powerShellQuote(arg)
		}
		ctx, err := n.prepareHerdrCoreProgram(context.Background(), h, cmd, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := herdrCoreProgramIn(ctx).Argv(); len(got) != 5 || got[3] != "-File" {
			t.Fatal(got)
		}
	}

	ctx, err := n.prepareHerdrCoreProgram(context.Background(), &herdrHost{}, "arbitrary shell syntax; untouched", "")
	if err != nil || herdrCoreProgramIn(ctx) != nil {
		t.Fatalf("other host changed: %v", err)
	}
}

func TestHerdrCoreNativePowerShellFallback(t *testing.T) {
	ps := powerShell7ForTest(t)
	dir := t.TempDir()
	n := &Node{dir: dir, home: dir}
	command := "& 'custom-launcher' --model " + powerShellQuote("x' & $()\nnext")
	ctx, err := n.prepareHerdrCoreProgram(t.Context(), hcHost(nativeFakeHC(t)), command, "")
	if err != nil {
		t.Fatal(err)
	}
	argv := herdrCoreProgramIn(ctx).Argv()
	if argv[0] != ps || len(argv) != 5 || argv[3] != "-File" {
		t.Fatal(argv)
	}
	content, err := os.ReadFile(argv[4])
	if err != nil || !strings.Contains(string(content), command) {
		t.Fatalf("%v %s", err, content)
	}
	t.Setenv("PERSONA_PWSH", "powershell.exe")
	if _, err := herdrCorePowerShell(); err == nil {
		t.Fatal("accepted Windows PowerShell 5")
	}
}

func TestHerdrCoreNativeFinishedPrompt(t *testing.T) {
	hc := nativeFakeHC(t)
	h := hcHost(hc)
	hc.setTerminals(map[string]any{"address": "t1", "state": "finished"})
	if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "must not run"); err == nil {
		t.Fatal("sent into exited program")
	}
	if len(hc.trace("terminal.send")) != 0 {
		t.Fatal("sent after exit")
	}
}

func TestHerdrCoreNativeColdCodexDiscovery(t *testing.T) {
	n := &Node{dir: t.TempDir(), home: t.TempDir()}
	ctx := withStartHost(context.Background(), host.HerdrCore)

	launcherCache.Lock()
	at := launcherCache.at
	launcherCache.at = time.Time{}
	launcherCache.Unlock()
	t.Cleanup(func() { launcherCache.Lock(); launcherCache.at = at; launcherCache.Unlock() })
	argv, ok := n.codexLauncher(ctx, "codex")
	if !ok || len(argv) == 0 {
		t.Fatalf("native Codex not found: %v", argv)
	}
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero()
	launcherCache.Unlock()
	if loaded {
		t.Fatal("native start loaded the shell launcher catalog")
	}
}

func TestHerdrCoreNativeDialogKeys(t *testing.T) {
	hc := nativeFakeHC(t)
	h := hcHost(hc)
	hc.setScreen("t1", "No selected")
	hc.handle("terminal.keys", func(p map[string]any) any {
		keys := p["keys"].([]any)
		if len(keys) != 1 {
			t.Errorf("batched keys: %v", keys)
		}
		if keys[0] == "down" {
			hc.setScreen("t1", "Yes selected")
		}
		return map[string]any{}
	})
	if err := h.SendKeys(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "down", "enter"); err != nil {
		t.Fatal(err)
	}
	calls := hc.trace("terminal.keys")
	if len(calls) != 2 || !strings.Contains(calls[0], `"down"`) || !strings.Contains(calls[1], `"enter"`) {
		t.Fatal(calls)
	}
}
