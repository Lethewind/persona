package runtimeextras

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestAgyAgentMCPInstallStateAndReconcile(t *testing.T) {
	dir := t.TempDir()
	hooksPath := filepath.Join(dir, "config", "hooks.json")
	mcpPath := AgyPluginFile(hooksPath, "mcp_config.json")

	wantDefault, err := AgyAgentMCPWanted("/opt/personad", "/home/u/.persona", "/home/u/.persona")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	if err := json.Unmarshal(wantDefault, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Command != "/opt/personad" || len(parsed.Args) != 1 || parsed.Args[0] != "mcp" {
		t.Fatalf("unexpected entry: %+v", parsed)
	}
	if parsed.Env["PERSONA_MCP_SCOPE"] != nodeclient.MCPScopeAgyAgent {
		t.Fatalf("scope = %q, want %q", parsed.Env["PERSONA_MCP_SCOPE"], nodeclient.MCPScopeAgyAgent)
	}
	if _, hasHome := parsed.Env["PERSONA_HOME"]; hasHome {
		t.Fatalf("default dir should not set PERSONA_HOME: %+v", parsed.Env)
	}

	wantCustom, err := AgyAgentMCPWanted("/opt/personad", "/custom/persona", "/home/u/.persona")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wantCustom), `"PERSONA_HOME":"/custom/persona"`) {
		t.Fatalf("custom dir missing PERSONA_HOME: %s", wantCustom)
	}

	if st, err := AgyAgentMCPState(mcpPath, wantDefault); err != nil || st != "missing" {
		t.Fatalf("initial state = %q, err=%v; want missing", st, err)
	}
	changed, err := InstallAgyAgentMCP(mcpPath, wantDefault)
	if err != nil || !changed {
		t.Fatalf("first install: changed=%v err=%v", changed, err)
	}
	if changed, err := InstallAgyAgentMCP(mcpPath, wantDefault); err != nil || changed {
		t.Fatalf("second install should be idempotent: changed=%v err=%v", changed, err)
	}
	if st, err := AgyAgentMCPState(mcpPath, wantDefault); err != nil || st != "installed" {
		t.Fatalf("installed state = %q, err=%v", st, err)
	}
	if st, err := AgyAgentMCPState(mcpPath, wantCustom); err != nil || st != "stale" {
		t.Fatalf("stale state = %q, err=%v", st, err)
	}

	// Combined plugin reconcile + state + uninstall lifecycle.
	wantHooks, err := AgyHooksWanted(func(ev string) string { return "/opt/personad hook --agy " + ev }, 5)
	if err != nil {
		t.Fatal(err)
	}
	hc, mc, he, me := ReconcileAgyPlugin(hooksPath, wantHooks, wantCustom)
	if he != nil || me != nil || !hc || !mc {
		t.Fatalf("reconcile: hc=%v mc=%v he=%v me=%v", hc, mc, he, me)
	}
	if st, err := AgyPluginState(hooksPath, wantHooks, wantCustom); err != nil || st != "installed" {
		t.Fatalf("plugin state = %q, err=%v", st, err)
	}
	if err := os.Remove(mcpPath); err != nil {
		t.Fatal(err)
	}
	if st, err := AgyPluginState(hooksPath, wantHooks, wantCustom); err != nil || st != "stale" {
		t.Fatalf("missing mcp_config.json should report stale, got %q err=%v", st, err)
	}
	if removed, err := UninstallAgyHooks(hooksPath); err != nil || !removed {
		t.Fatalf("uninstall: removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(filepath.Dir(mcpPath)); !os.IsNotExist(err) {
		t.Fatalf("plugin directory remained after uninstall: err=%v", err)
	}
}

func TestAgyAgentMCPPreservesOtherEntriesAndFailsClosedOnBadJSON(t *testing.T) {
	dir := t.TempDir()
	mcpPath := filepath.Join(dir, "mcp_config.json")
	existing := `{"extra":true,"mcpServers":{"other":{"command":"echo"}}}` + "\n"
	if err := os.WriteFile(mcpPath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := AgyAgentMCPWanted("/opt/personad", "/home/u/.persona", "/home/u/.persona")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := InstallAgyAgentMCP(mcpPath, want); err != nil || !changed {
		t.Fatalf("install merge: changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(mcpPath)
	if !strings.Contains(string(raw), `"extra": true`) || !strings.Contains(string(raw), `"other"`) || !strings.Contains(string(raw), `"persona-agy"`) {
		t.Fatalf("merged config lost entries: %s", raw)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"mcpServers":["not-an-object"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallAgyAgentMCP(badPath, want); err == nil {
		t.Fatal("expected error for non-object mcpServers")
	}
}

func TestAuthorizeAgyAgentMCPMatrix(t *testing.T) {
	paneRefs := func(env map[string]string) []string {
		if p := env["HERDR_PANE_ID"]; p != "" {
			return []string{p}
		}
		return nil
	}

	cases := []struct {
		name string
		in   AgyAgentAuth
		want bool
	}{
		{
			name: "persona-started herdr agy with matching lineage and node ownership",
			in: NewAgyAgentAuth("w1:p1", false, false, false, false, false).
				WithLineage([]int{200, 100}, func(pid int) map[string]string {
					if pid == 100 {
						return map[string]string{"HERDR_PANE_ID": "w1:p1"}
					}
					return nil
				}, paneRefs).
				WithOwnedPane(func(p string) bool { return p == "w1:p1" }),
			want: true,
		},
		{
			name: "forged env vars without node-owned pane denied",
			in: NewAgyAgentAuth("w1:p1", false, false, false, false, false).
				WithLineage([]int{200, 100}, func(pid int) map[string]string {
					if pid == 100 {
						return map[string]string{"HERDR_PANE_ID": "w1:p1", "PERSONA_AGENT": "1", "HERDR_AGENT": "agy"}
					}
					return nil
				}, paneRefs).
				WithOwnedPane(func(string) bool { return false }),
			want: false,
		},
		{
			name: "persona-owned agy pane steady state without process env",
			in:   NewAgyAgentAuth("w1:p1", false, false, false, false, false).WithOwnedPane(func(p string) bool { return p == "w1:p1" }),
			want: true,
		},
		{
			name: "antigravity desktop denied",
			in:   NewAgyAgentAuth("w1:p1", true, false, false, false, false).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "acp runtime worker denied",
			in:   NewAgyAgentAuth("w1:p1", false, false, false, true, false).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "assistant flag denied",
			in:   NewAgyAgentAuth("w1:p1", false, true, false, false, false).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "guest flag denied",
			in:   NewAgyAgentAuth("w1:p1", false, false, true, false, false).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "assistant caller lineage denied",
			in:   NewAgyAgentAuth("w1:p1", false, false, false, false, true).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "external terminal agy without pane denied",
			in:   NewAgyAgentAuth("", false, false, false, false, false).WithOwnedPane(func(string) bool { return true }),
			want: false,
		},
		{
			name: "user-opened herdr agy not owned by persona denied",
			in: NewAgyAgentAuth("w1:p9", false, false, false, false, false).
				WithLineage([]int{300, 299}, func(pid int) map[string]string {
					if pid == 299 {
						return map[string]string{"HERDR_PANE_ID": "w1:p9", "HERDR_AGENT": "agy"}
					}
					return nil
				}, paneRefs).
				WithOwnedPane(func(string) bool { return false }),
			want: false,
		},
		{
			name: "spoofed pane id rejected against os process env",
			in: NewAgyAgentAuth("w1:p1", false, false, false, false, false).
				WithLineage([]int{400, 399}, func(pid int) map[string]string {
					if pid == 399 {
						return map[string]string{"HERDR_PANE_ID": "w1:p2", "PERSONA_AGENT": "1", "HERDR_AGENT": "agy"}
					}
					return nil
				}, paneRefs).
				WithOwnedPane(func(p string) bool { return p == "w1:p1" }),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AuthorizeAgyAgentMCP(tc.in); got != tc.want {
				t.Fatalf("AuthorizeAgyAgentMCP = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAgyStartPanesRefCountAndIdempotentRelease(t *testing.T) {
	var nilPanes *AgyStartPanes
	if nilPanes.Has("w1:p1") {
		t.Fatal("nil receiver must report false")
	}
	nilPanes.Begin("w1:p1")()

	var panes AgyStartPanes
	panes.Begin("")()
	if panes.Has("") || panes.Has("w1:p1") {
		t.Fatal("empty state should not match")
	}
	r1 := panes.Begin("w1:p1")
	r2 := panes.Begin(" w1:p1 ")
	if !panes.Has("w1:p1") {
		t.Fatal("pane should be active after Begin")
	}
	r1()
	r1() // idempotent second release must not decrement below r2
	if !panes.Has("w1:p1") {
		t.Fatal("pane should stay active until overlapping launch finishes")
	}
	r2()
	if panes.Has("w1:p1") {
		t.Fatal("pane should be cleared after final release")
	}
}

func TestProbeOwnedAgyPaneTimeoutAndNilSafety(t *testing.T) {
	if ProbeOwnedAgyPane(t.Context(), 50*time.Millisecond, nil) {
		t.Fatal("nil liveCheck must fail closed")
	}
	var gotDeadline bool
	if !ProbeOwnedAgyPane(context.TODO(), 200*time.Millisecond, func(ctx context.Context) bool {
		_, gotDeadline = ctx.Deadline()
		return true
	}) || !gotDeadline {
		t.Fatalf("expected bounded context deadline, gotDeadline=%v", gotDeadline)
	}
	if ProbeOwnedAgyPane(t.Context(), 10*time.Millisecond, func(ctx context.Context) bool {
		<-ctx.Done()
		return false
	}) {
		t.Fatal("timed out probe must fail closed")
	}
}

func TestPathUnderResolvesAncestorSymlinks(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if !PathUnder(realDir, filepath.Join(linkDir, "future", "transcript.jsonl")) {
		t.Fatal("non-existent leaf under symlinked ancestor should match")
	}
	if PathUnder(realDir, filepath.Join(realDir, "..", "outside")) {
		t.Fatal("traversal outside root must be rejected")
	}
	if PathUnder("", realDir) || PathUnder(realDir, "") {
		t.Fatal("empty dir or path must be rejected")
	}
}

func TestAgyHooksUninstallWithInvalidLegacyJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "hooks.json")
	for p, body := range map[string]string{
		path:                               "{invalid",
		AgyPluginFile(path, "hooks.json"):  "{}",
		AgyPluginFile(path, "plugin.json"): AgyPluginManifest,
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := UninstallAgyHooks(path); !changed || err == nil {
		t.Fatalf("uninstall must remove plugin and report legacy error: %v %v", changed, err)
	}
	if _, err := os.Stat(filepath.Dir(AgyPluginFile(path, "hooks.json"))); !os.IsNotExist(err) {
		t.Fatalf("plugin directory remains: %v", err)
	}
}

func TestAgyHooksInstallReplacesAndPreservesOthers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "hooks.json")
	other := `{
  "herdr": {
    "PreInvocation": [{"command": "bash x", "timeout": 10, "type": "command"}]
  },
  "moshi-hook": {"Stop": [{"command": "m", "timeout": 5, "type": "command"}], "enabled": true},
  "persona": {"Stop": [{"command": "old hook"}]}
}
`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := AgyHooksWanted(func(ev string) string {
		return "'/opt/my tools/personad' hook --persona-home /data/persona --agy " + ev
	}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := AgyHooksState(path, want); st != "missing" {
		t.Fatalf("state before = %q", st)
	}
	changed, err := InstallAgyHooks(path, want)
	if err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	if changed, _ = InstallAgyHooks(path, want); changed {
		t.Error("second install rewrote the file")
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"herdr"`) || !strings.Contains(string(b), `"moshi-hook"`) || !strings.Contains(string(b), `"enabled": true`) || !strings.Contains(string(b), "bash x") || strings.Contains(string(b), `"persona"`) {
		t.Fatalf("legacy cleanup changed other groups: %s", b)
	}
	var top map[string]map[string]json.RawMessage
	b, _ = os.ReadFile(AgyPluginFile(path, "hooks.json"))
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || len(top[AgyHooksGroup]) != 4 {
		t.Fatalf("groups after install: %s", b)
	}
	manifest, _ := os.ReadFile(filepath.Join(dir, "config", "plugins", "persona-agy", "plugin.json"))
	var meta map[string]string
	if json.Unmarshal(manifest, &meta) != nil || meta["name"] != "persona-agy" || meta["version"] != "1.0.0" {
		t.Fatalf("manifest: %s", manifest)
	}
	for _, event := range []string{"SessionStart", "PreInvocation", "PostToolUse", "Stop"} {
		var entries []map[string]json.RawMessage
		if json.Unmarshal(top[AgyHooksGroup][event], &entries) != nil || len(entries) != 1 {
			t.Fatalf("invalid %s entries", event)
		}
		if event == "PostToolUse" {
			var hooks []map[string]json.RawMessage
			if string(entries[0]["matcher"]) != `"*"` || entries[0]["command"] != nil || json.Unmarshal(entries[0]["hooks"], &hooks) != nil || len(hooks) != 1 || hooks[0]["command"] == nil {
				t.Fatal("PostToolUse must use a native matcher group")
			}
		} else if entries[0]["command"] == nil || entries[0]["hooks"] != nil {
			t.Fatalf("%s must use flat hook entries", event)
		}
	}
	if st, _ := AgyHooksState(path, want); st != "installed" {
		t.Errorf("state = %q", st)
	}
	moved, _ := AgyHooksWanted(func(ev string) string { return "/elsewhere/personad hook --persona-home /data/persona --agy " + ev }, 5)
	if st, _ := AgyHooksState(path, moved); st != "stale" {
		t.Errorf("state for a moved binary = %q", st)
	}
	if changed, _ = InstallAgyHooks(path, moved); !changed {
		t.Error("a stale entry was not rewritten")
	}
	if changed, err = UninstallAgyHooks(path); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
	b, _ = os.ReadFile(path)
	if (strings.Contains(string(b), "persona") && strings.Contains(string(b), "--agy")) || !strings.Contains(string(b), `"herdr"`) || !strings.Contains(string(b), `"moshi-hook"`) {
		t.Errorf("unexpected hooks.json after uninstall: %s", b)
	}
	if changed, _ = UninstallAgyHooks(path); changed {
		t.Error("uninstall of nothing rewrote the file")
	}
}
