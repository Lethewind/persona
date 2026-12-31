package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestAgyDesktopA2ACallerVerification(t *testing.T) {
	n, _ := runtimeNode(t)
	const (
		rawA  = "aaaa1111-1111-4111-8111-111111111111"
		rawB  = "bbbb2222-2222-4222-8222-222222222222"
		sessA = "desktop-agy-" + rawA
		sessB = "desktop-agy-" + rawB
	)

	hello := map[string]any{
		"runtime":   "desktop-agy",
		"agent":     "antigravity-desktop",
		"name":      "Antigravity Desktop",
		"version":   "0.1.0",
		"host_pids": []int{5000},
		"caps":      map[string]any{"assistant": false},
	}
	rt, err := helloAt(t, n.runtimeHost.path, withInstance(hello, "desktop-main"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, rt, sessA, sessB)
	setRuntimeConnPID(t, n, "desktop-agy", 4000) // launchd companion PID (sibling of language_server 5000)

	origHubPIDs := agyDesktopHubPIDsOf
	t.Cleanup(func() { agyDesktopHubPIDsOf = origHubPIDs })
	agyDesktopHubPIDsOf = func(string) []int { return nil }

	parents := map[int]int{
		// language_server (5000) -> direct MCP server (5100)
		5100: 5000,
		// language_server (5000) -> shell (5200) -> personad tool (5201)
		5200: 5000,
		5201: 5200,
		// language_server (5000) -> shell (5300 pinned to rawA) -> spoofed child (5301 forging rawB)
		5300: 5000,
		5301: 5300,
		// language_server (5000) -> env-less shell (5400) -> grandchild (5401 forging MCPConversationID)
		5400: 5000,
		5401: 5400,
		// second language_server (6000) -> shell (6100) -> personad tool (6101)
		6100: 6000,
		6101: 6100,
		// unrelated process tree (9000 -> 9001)
		9001: 9000,
	}
	envs := map[int]map[string]string{
		5200: {agyConversationEnv: rawA},
		5201: {agyConversationEnv: rawA},
		5300: {agyConversationEnv: rawA},
		5301: {agyConversationEnv: rawB, "PERSONA_SESSION_ID": sessB},
		6100: {agyConversationEnv: rawB},
		6101: {agyConversationEnv: rawB},
		9000: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
		9001: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
	}
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string { return envs[pid] }
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 1, nil
	}

	// 1. Verified via hello host_pids (CLI tool inside language_server -> shell -> personad).
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != sessA {
		t.Fatalf("desktop-agy CLI caller via host_pids = %q, want %q", got, sessA)
	}
	// 2. Direct MCP server child (runtimeIdx == 1) carrying MCPConversationID in _meta.
	if got := n.a2aAgentCallerOf(5100, parent, sockRequest{Kind: "mcp.call", Name: "a2a_sessions", MCPConversationID: rawA}, ""); got != sessA {
		t.Fatalf("desktop-agy direct MCP caller via _meta = %q, want %q", got, sessA)
	}
	// 3. Grandchild shell (runtimeIdx == 2) attempting to spoof MCPConversationID is rejected (both env-less and mismatching).
	if got := n.a2aAgentCallerOf(5401, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", MCPConversationID: rawB}, ""); got != "" {
		t.Fatalf("env-less grandchild shell spoofed MCPConversationID as %q", got)
	}
	if got := n.a2aAgentCallerOf(5301, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", MCPConversationID: rawB}, ""); got != "" {
		t.Fatalf("mismatching grandchild shell spoofed MCPConversationID as %q", got)
	}
	// 4. Child inside rawA shell forging rawB env is rejected when claiming sessB.
	if got := n.a2aAgentCallerOf(5301, parent, sockRequest{Kind: "mcp.call", Name: "a2a_send", SessionID: sessB}, sessB); got != "" {
		t.Fatalf("cross-session spoof succeeded as %q", got)
	}
	// 5. Unrelated local process forging env is rejected.
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("unrelated process forged desktop-agy caller as %q", got)
	}

	// 6. Dynamic runtime.host_pids event updates verified host PIDs to 6000 and drops 5000.
	if err := rt.peer.Notify("runtime.host_pids", map[string]any{"pids": []int{6000}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime.host_pids applied", func() bool {
		return n.a2aAgentCallerOf(6101, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, "") == sessB
	})
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("old host_pid still verified after runtime.host_pids replacement: %q", got)
	}

	// 7. Hub daemon discovery fallback (agyDesktopHubPIDsOf) verifies language_server even without companion host_pids.
	if err := rt.peer.Notify("runtime.host_pids", map[string]any{"pids": []int{}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "host_pids cleared", func() bool {
		return n.a2aAgentCallerOf(6101, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, "") == ""
	})
	agyDesktopHubPIDsOf = func(string) []int { return []int{5000} }
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != sessA {
		t.Fatalf("hub discovery fallback failed: got %q, want %q", got, sessA)
	}

	// 8. Remote daemon runtime never vouches for local processes.
	hDesk := setRuntimeConnPID(t, n, "desktop-agy", 4000)
	hDesk.mu.Lock()
	hDesk.daemon = "remote-daemon"
	saidHello(hDesk)
	hDesk.mu.Unlock()
	if got := n.a2aAgentCallerOf(5201, parent, sockRequest{Kind: "cli.call", Name: "a2a_sessions"}, ""); got != "" {
		t.Fatalf("remote daemon desktop-agy vouched for local process as %q", got)
	}
}

func TestReadAgyDesktopHubPIDsValidation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	origAlive := agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopHubAlive = origAlive })
	agyDesktopHubAlive = func(pid, port int) bool { return pid == 7777 && port == 51234 }
	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(daemonDir, "hub_51234.json")
	if err := os.WriteFile(valid, []byte(`{"pid":7777,"httpPort":51234,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Stale/dead hub descriptor is ignored even when file invariants pass.
	dead := filepath.Join(daemonDir, "hub_51237.json")
	if err := os.WriteFile(dead, []byte(`{"pid":7778,"httpPort":51237,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Mismatched port is ignored.
	badPort := filepath.Join(daemonDir, "hub_51235.json")
	if err := os.WriteFile(badPort, []byte(`{"pid":8888,"httpPort":99999,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// World-readable file is ignored on Unix.
	if runtime.GOOS != "windows" {
		world := filepath.Join(daemonDir, "hub_51236.json")
		if err := os.WriteFile(world, []byte(`{"pid":9999,"httpPort":51236,"csrfToken":"tok"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(world, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pids := readAgyDesktopHubPIDs(home)
	if len(pids) != 1 || pids[0] != 7777 {
		t.Fatalf("readAgyDesktopHubPIDs = %v, want [7777]", pids)
	}
}

func TestReadAgyDesktopHubPIDsIDEAndEnvDir(t *testing.T) {
	origAlive := agyDesktopHubAlive
	t.Cleanup(func() { agyDesktopHubAlive = origAlive })
	agyDesktopHubAlive = func(int, int) bool { return true }
	writeHub := func(t *testing.T, root string, port, pid int) {
		t.Helper()
		daemonDir := filepath.Join(root, "daemon")
		if err := os.MkdirAll(daemonDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port))
		raw := fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok"}`, pid, port)
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("discovers antigravity-ide descriptor when default antigravity dir is absent", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52001, 4100)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4100}) {
			t.Fatalf("readAgyDesktopHubPIDs(ide only) = %v, want [4100]", pids)
		}
	})

	t.Run("merges both antigravity and antigravity-ide descriptors", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52002, 4200)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4100, 4200}) {
			t.Fatalf("readAgyDesktopHubPIDs(both) = %v, want [4100 4200]", pids)
		}
	})

	t.Run("scopes strictly to ANTIGRAVITY_APP_DATA_DIR when set", func(t *testing.T) {
		home := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "custom-agy-desktop")
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, customDir, 52003, 4300)
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", customDir)

		pids := readAgyDesktopHubPIDs(home)
		if !slices.Equal(pids, []int{4300}) {
			t.Fatalf("readAgyDesktopHubPIDs(env) = %v, want [4300]", pids)
		}
		// agyDesktopHostPIDs also honors ANTIGRAVITY_APP_DATA_DIR when n.home is empty.
		n := &Node{}
		if got := n.agyDesktopHostPIDs(); !slices.Equal(got, []int{4300}) {
			t.Fatalf("agyDesktopHostPIDs(empty home, env set) = %v, want [4300]", got)
		}
	})
}
