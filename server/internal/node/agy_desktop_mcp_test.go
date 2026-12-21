//go:build !node_shard || node_agy

package node

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestAgyDesktopMCPReconcileAndInvariants(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	t.Setenv("PERSONA_HOME", "")

	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	bin := filepath.Join(dir, "bin", execName(nodeproto.ProgramPersonaNode))
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home, dir: dir, bin: bin}
	cfgPath := n.agyDesktopMCPConfigFile()

	// 1. Desktop absent -> ensureAgyDesktopMCP does nothing and creates no config file.
	n.ensureAgyDesktopMCP()
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected no mcp_config.json when Desktop is absent, stat err=%v", err)
	}

	// 2. Desktop present + 0-byte mcp_config.json -> initializes persona-desktop entry.
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.ensureAgyDesktopMCP()

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal initialized mcp_config.json: %v\n%s", err, raw)
	}
	entry, ok := parsed.MCPServers[agyDesktopMCPServerName]
	if !ok {
		t.Fatalf("missing %q in %s", agyDesktopMCPServerName, raw)
	}
	if entry.Command != bin || len(entry.Args) != 1 || entry.Args[0] != "mcp" || entry.Env["PERSONA_MCP_SCOPE"] != nodeclient.MCPScopeDesktop {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	if _, hasHome := entry.Env["PERSONA_HOME"]; hasHome {
		t.Fatalf("default data dir should omit PERSONA_HOME: %+v", entry.Env)
	}

	// 3. Strictly idempotent: second run does not rewrite file or alter mtime.
	past := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(cfgPath, past, past); err != nil {
		t.Fatal(err)
	}
	want, err := agyDesktopMCPWanted(bin, dir, home)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := installAgyDesktopMCP(cfgPath, want)
	if err != nil || changed {
		t.Fatalf("idempotent install = (%v, %v), want (false, nil)", changed, err)
	}
	if st, err := os.Stat(cfgPath); err != nil || !st.ModTime().Equal(past) {
		t.Fatalf("idempotent install modified file mtime: got %v, want %v (err=%v)", st.ModTime(), past, err)
	}

	// 4. Existing user mcpServers (including user's own "persona") and top-level keys are preserved verbatim.
	existing := "{\n  \"theme\": \"dark\",\n  \"mcpServers\": {\n    \"persona\": {\"command\": \"/custom/persona\", \"args\": [\"mcp\"]},\n    \"docs\": {\"command\": \"npx\", \"args\": [\"docs-mcp\"]}\n  }\n}\n"
	if err := os.WriteFile(cfgPath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err = installAgyDesktopMCP(cfgPath, want)
	if err != nil || !changed {
		t.Fatalf("merge install = (%v, %v), want (true, nil)", changed, err)
	}
	mergedRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(mergedRaw, &merged); err != nil {
		t.Fatalf("unmarshal merged: %v", err)
	}
	if merged["theme"] != "dark" {
		t.Fatalf("top-level key lost: %v", merged)
	}
	servers, _ := merged["mcpServers"].(map[string]any)
	for _, key := range []string{"persona", "docs", agyDesktopMCPServerName} {
		if _, ok := servers[key]; !ok {
			t.Fatalf("missing server %q after merge: %s", key, mergedRaw)
		}
	}

	// 5. Uninstall removes only persona-desktop, preserves user servers, writes opt-out, and blocks future ensure.
	var out bytes.Buffer
	if err := runAgyDesktopMCPCommand(home, dir, bin, []string{"uninstall"}, &out); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !n.agyDesktopMCPOptedOut() {
		t.Fatal("expected opt-out file after uninstall")
	}
	afterUninstall, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var afterMap map[string]any
	if err := json.Unmarshal(afterUninstall, &afterMap); err != nil {
		t.Fatal(err)
	}
	afterServers, _ := afterMap["mcpServers"].(map[string]any)
	if _, exists := afterServers[agyDesktopMCPServerName]; exists {
		t.Fatalf("persona-desktop still present after uninstall: %s", afterUninstall)
	}
	if _, ok := afterServers["persona"]; !ok || afterServers["docs"] == nil || afterMap["theme"] != "dark" {
		t.Fatalf("uninstall damaged other config entries: %s", afterUninstall)
	}

	// ensureAgyDesktopMCP and ensureAgyDesktopMCPForRuntime both respect opt-out.
	n.ensureAgyDesktopMCP()
	n.ensureAgyDesktopMCPForRuntime()
	if st, err := agyDesktopMCPState(cfgPath, want); err != nil || st != "missing" {
		t.Fatalf("state after opted-out ensure = (%q, %v), want (missing, nil)", st, err)
	}

	out.Reset()
	if err := runAgyDesktopMCPCommand(home, dir, bin, []string{"status"}, &out); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "opted-out") {
		t.Fatalf("status output = %q, want opted-out", out.String())
	}

	// install clears opt-out and restores the entry.
	out.Reset()
	if err := runAgyDesktopMCPCommand(home, dir, bin, []string{"install"}, &out); err != nil {
		t.Fatalf("install: %v", err)
	}
	if n.agyDesktopMCPOptedOut() {
		t.Fatal("install should remove opt-out file")
	}
	if st, err := agyDesktopMCPState(cfgPath, want); err != nil || st != "installed" {
		t.Fatalf("state after install = (%q, %v), want (installed, nil)", st, err)
	}
}

func TestAgyDesktopMCPMalformedSymlinkAndCustomDir(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	t.Setenv("PERSONA_HOME", "")

	home := t.TempDir()
	customDir := filepath.Join(home, ".persona-alt")
	bin := filepath.Join(customDir, "bin", execName(nodeproto.ProgramPersonaNode))
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := agyDesktopMCPWanted(bin, customDir, home)
	if err != nil {
		t.Fatal(err)
	}
	// Custom non-default dir carries PERSONA_HOME.
	if !strings.Contains(string(want), `"PERSONA_HOME"`) {
		t.Fatalf("custom dir entry missing PERSONA_HOME: %s", want)
	}

	// Malformed JSON and non-object mcpServers are left completely untouched.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"invalid json", "{broken"},
		{"top array", "[1,2,3]"},
		{"non-object mcpServers", `{"mcpServers": ["not-an-object"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "mcp_config.json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			changed, err := installAgyDesktopMCP(p, want)
			if err == nil || changed {
				t.Fatalf("install on %s = (%v, %v), want (false, error)", tc.name, changed, err)
			}
			got, _ := os.ReadFile(p)
			if string(got) != tc.body {
				t.Fatalf("malformed file was modified: got %q, want %q", got, tc.body)
			}
		})
	}

	// Scoped nodes never touch mcp_config.json.
	scopedHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(scopedHome, ".gemini", "antigravity"), 0o755); err != nil {
		t.Fatal(err)
	}
	scoped := &Node{home: scopedHome, dir: customDir, bin: bin, sessionScope: &nodeSessionScope{claude: scopedHome}}
	scoped.ensureAgyDesktopMCP()
	scoped.ensureAgyDesktopMCPForRuntime()
	if _, err := os.Stat(scoped.agyDesktopMCPConfigFile()); !os.IsNotExist(err) {
		t.Fatalf("scoped node wrote mcp_config.json: err=%v", err)
	}

	// Symlink preservation on Unix.
	if runtime.GOOS != "windows" {
		dotDir := t.TempDir()
		realTarget := filepath.Join(dotDir, "dotfiles-mcp.json")
		if err := os.WriteFile(realTarget, []byte("{\"mcpServers\":{\"other\":{\"command\":\"echo\"}}}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkDir := t.TempDir()
		linkPath := filepath.Join(linkDir, "mcp_config.json")
		if err := os.Symlink(realTarget, linkPath); err != nil {
			t.Fatal(err)
		}
		changed, err := installAgyDesktopMCP(linkPath, want)
		if err != nil || !changed {
			t.Fatalf("symlink install = (%v, %v), want (true, nil)", changed, err)
		}
		info, err := os.Lstat(linkPath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink was not preserved: info=%v err=%v", info, err)
		}
		targetRaw, err := os.ReadFile(realTarget)
		if err != nil || !strings.Contains(string(targetRaw), agyDesktopMCPServerName) || !strings.Contains(string(targetRaw), `"other"`) {
			t.Fatalf("symlink target content = %q, err=%v", targetRaw, err)
		}

		// Dangling symlink is left untouched.
		dangling := filepath.Join(linkDir, "dangling.json")
		if err := os.Symlink(filepath.Join(dotDir, "does-not-exist.json"), dangling); err != nil {
			t.Fatal(err)
		}
		if changed, err := installAgyDesktopMCP(dangling, want); err == nil || changed {
			t.Fatalf("dangling symlink install = (%v, %v), want (false, error)", changed, err)
		}
	}
}
