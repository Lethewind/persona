package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Run the packaged entry points in separate processes, including os.Executable,
// the node's probe and the shell command read back from hooks.json.
func TestCodexHookVersionHandoff(t *testing.T) {
	name := currentExtensionID + "-" + runtime.GOOS + "-" + runtime.GOARCH
	binary := filepath.Join(t.TempDir(), name)
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	e := newAgyTestEnv(t, "")
	root := filepath.Join(e.home, "user's files", "node-plugins", legacyExtensionID)
	data := filepath.Join(root, "data")
	link := filepath.Join(data, "hook-bin")
	codex := filepath.Join(e.home, ".codex")
	trae := filepath.Join(e.home, ".trae", "cli")
	path := codexHooksPath(codex)
	const user = `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"command":"persona codex-hook"},{"command":"user-check"}]}],"Stop":[]},"other":true}`
	writeJSON(t, path, user)
	writeJSON(t, codexHooksPath(trae), user)
	old := codexHookCommand(filepath.Join(root, "0.3.1", "bin", name), "codex", codex, data)
	if _, err := installHookWith(path, codexHookMatcher, old); err != nil {
		t.Fatal(err)
	}
	read := func() []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	legacy := read()
	t.Logf("0.3.1: %d bytes, sha256 %x", len(legacy), sha256.Sum256(legacy))
	var before []byte
	var prior os.FileInfo
	var command string
	for _, v := range []string{"0.3.2", "0.3.3"} {
		pkg := filepath.Join(root, v)
		bin := filepath.Join(pkg, "bin", name)
		if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(binary, bin); err != nil {
			t.Fatal(err)
		}
		run := exttest.Program(t, bin, "node")
		exttest.StartWith(t, manifest, run, func(p *wire.InitializeParams) {
			p.Extension.Dir, p.Extension.DataDir, p.Extension.Version = pkg, data, v
		})
		if target, err := os.Readlink(link); err != nil || target != bin {
			t.Fatalf("%s: link target %q, want %q (err %v)", v, target, bin, err)
		}
		body := read()
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if prior != nil && (!bytes.Equal(before, body) || !os.SameFile(prior, st) || !prior.ModTime().Equal(st.ModTime())) {
			t.Fatal("upgrade rewrote hooks.json")
		}
		before, prior = body, st
		t.Logf("%s: %d bytes, sha256 %x", v, len(body), sha256.Sum256(body))
		if backup, err := os.ReadFile(path + settingsBackupSuffix); err != nil || !bytes.Equal(backup, legacy) {
			t.Fatalf("lost pre-migration backup: %v", err)
		}
		command = installedCommand(t, body)
		if command != codexHookCommand(link, "codex", codex, data) {
			t.Fatalf("unexpected command: %s", command)
		}
		traeBody, err := os.ReadFile(codexHooksPath(trae))
		if err != nil {
			t.Fatal(err)
		}
		if installedCommand(t, traeBody) != codexHookCommand(link, "traex", trae, data) {
			t.Fatal("TRAE did not share the stable link")
		}
		checkHook := func(want string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "sh", "-c", command)
			cmd.Stdin = strings.NewReader(`{"hook_event_name":"PermissionRequest","permission_mode":"bypassPermissions","tool_name":"read_file"}`)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Fatalf("%s: hook returned %q, %v", v, out, err)
			}
		}
		checkHook(allowOutput + "\n")
		if err := run.ToProgram.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-run.Exited:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("node did not exit")
		}
		checkHook("")
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
	}

	// A single user group may contain both generations, even after package removal.
	mixed := user
	for _, cmd := range []string{strings.Replace(old, tagFlag, renamedTagFlag, 1), command} {
		handler, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		mixed = strings.Replace(mixed, `"hooks":[`, `"hooks":[`+string(handler)+",", 1)
	}
	writeJSON(t, path, mixed)
	if !hasHook(path) {
		t.Fatal("missing tagged entries before cleanup")
	}
	for range 2 {
		cmd := exec.CommandContext(t.Context(), binary, "uninstall-hooks", codex, trae)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cleanup: %v\n%s", err, out)
		}
		assertHookSettings(t, path, user)
		assertHookSettings(t, codexHooksPath(trae), user)
	}
}

func installedCommand(t *testing.T, body []byte) string {
	t.Helper()
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	groups := doc.Hooks["PermissionRequest"]
	if len(groups) != 2 || len(groups[1].Hooks) != 1 {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	return groups[1].Hooks[0].Command
}

func TestCodexHookLinkRepairAndConflict(t *testing.T) {
	e := newAgyTestEnv(t, "")
	path := filepath.Join(e.home, ".codex", "hooks.json")
	writeJSON(t, path, `{}`)
	link := filepath.Join(e.data, codexHookLink)
	decoy := filepath.Join(e.data, "decoy")
	writeHookExecutable(t, decoy, "exit 7")
	if err := os.Symlink(decoy, link); err != nil {
		t.Fatal(err)
	}
	n, ctx := startProbeTestNode(t, e, workingHookExecutable(t))
	check := func() {
		t.Helper()
		if target, err := os.Readlink(link); err != nil || target != n.bin || !hasHook(path) {
			t.Fatalf("expected a working hook, link target %q, err %v", target, err)
		}
	}
	check()
	before, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	n.refresh(ctx)
	if after, err := os.Lstat(link); err != nil || !os.SameFile(before, after) {
		t.Fatal("ordinary refresh replaced the link")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	probeTestStatus(t, n, ctx)
	check()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, link, "keep this file")
	n.refresh(ctx)
	if b, err := os.ReadFile(link); err != nil || string(b) != "keep this file" || hasHook(path) {
		t.Fatalf("link conflict failed to disable the hook safely: %q, %v", b, err)
	}
	if !hasHook(settingsPath(e.claude)) || !hasAgyHook(agyHooksPath(e.gemini)) {
		t.Fatal("link conflict disabled another harness")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	n.refresh(ctx)
	check()
	n.mu.Lock()
	working := n.bin
	n.bin = decoy
	n.mu.Unlock()
	n.refresh(ctx)
	if target, err := os.Readlink(link); err != nil || target != working || hasHook(path) {
		t.Fatalf("published a failed probe or retained its entry: %q, %v", target, err)
	}
}
