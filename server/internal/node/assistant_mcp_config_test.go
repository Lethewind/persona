//go:build !node_shard || node_assistant

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Deliberately contains JSON escapes, whitespace, spaces and non-ASCII path components.
const windowsMCPJSON = "{\n" + `  "mcpServers": {"persona": {"command": "C:\\Program Files\\café\\personad.exe", "args": ["mcp"], "env": {"PERSONA_HOME": "C:\\Users\\café user\\.persona", "EXAMPLE_SECRET": "test-only-credential", "PATTERN": "\\w+\\d"}}}` + "\n}"

// HOME must already be isolated (cliTest does this for launch tests).
func assistantMCPTestCache(t *testing.T) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "cache space café")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LocalAppData", cache)
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "persona", "assistant-mcp")
}

func windowsAssistantMCPTest(t *testing.T) {
	t.Helper()
	original := assistantCLIMCPFlags
	t.Cleanup(func() { assistantCLIMCPFlags = original })
	assistantCLIMCPFlags = func(flags []string) ([]string, func(), error) {
		return assistantCLIMCPFlagsForOS("windows", flags)
	}
}

func TestAssistantMCPFileStartFailure(t *testing.T) {
	f := cliTest(t)
	assistantMCPTestCache(t)
	windowsAssistantMCPTest(t)
	cwd := t.TempDir()
	var path string
	assistantCLIMCPFlags = func(flags []string) ([]string, func(), error) {
		args, cleanup, err := assistantCLIMCPFlagsForOS("windows", flags)
		if err == nil {
			path = mcpFlag(t, args, "--mcp-config")
			// The file exists, but cmd.Start must fail: its cwd vanished after preparation.
			if removeErr := os.RemoveAll(cwd); removeErr != nil {
				t.Fatal(removeErr)
			}
		}
		return args, cleanup, err
	}
	p, err := f.n.spawnClaude("11111111-2222-3333-4444-555555555555", cwd, "claude", false, false)
	if p != nil {
		p.stop()
	}
	if err == nil || !strings.Contains(err.Error(), "start claude:") || path == "" {
		t.Fatalf("did not reach the process start failure: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("start failure left the MCP file: %v", err)
	}
}

func TestAssistantMCPFileProcessExit(t *testing.T) {
	for _, end := range []string{"stdin-close", "stop", "launcher-failure"} {
		t.Run(end, func(t *testing.T) {
			f := cliTest(t)
			assistantMCPTestCache(t)
			windowsAssistantMCPTest(t)
			launcher := "claude"
			execution := modelExecution{}
			if end == "launcher-failure" {
				launcher = "false"
				f.n.setManaged([]proto.ManagedLauncher{{Name: launcher}})
			}
			p, err := f.n.spawnClaude("11111111-2222-3333-4444-555555555555", t.TempDir(), launcher, false, false, execution)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.stop)
			path := mcpFlag(t, p.cmd.Args, "--mcp-config")
			if !filepath.IsAbs(path) {
				t.Fatal("CLI did not receive a config file")
			}
			if end != "launcher-failure" {
				select {
				case <-p.ready:
				case <-p.exited:
					t.Fatal("fake CLI exited before initialization")
				case <-time.After(5 * time.Second):
					t.Fatal("fake CLI did not initialize")
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("config removed before process exit: %v", err)
				}
				if end == "stop" {
					p.stop()
				} else {
					_ = p.stdin.Close()
				}
			}
			select {
			case <-p.exited:
			case <-time.After(5 * time.Second):
				t.Fatal("fake CLI did not exit")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("process exit left the MCP file: %v", err)
			}
		})
	}
}
