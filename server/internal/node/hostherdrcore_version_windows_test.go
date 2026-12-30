//go:build !node_shard || node_host

package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

// node.info publishes the shell probe with claudeV.set. Its cached answer must
// not decide the capabilities of the independently resolved native executable.
func TestHerdrCoreNativeVersionCacheIgnoresShellRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, shell, native string
		plugins             bool
	}{
		{"missing_shell", "", "2.1.336", true},
		{"older_shell_cli", "2.0.9", "2.1.336", true},
		{"older_native_cli", "2.1.336", "2.0.9", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := herdrCoreClaudeVersionOf
			t.Cleanup(func() { herdrCoreClaudeVersionOf = old })
			probes := 0
			herdrCoreClaudeVersionOf = func(context.Context) string {
				probes++
				return tc.native
			}
			n := &Node{dir: t.TempDir(), home: t.TempDir()}
			ctx := withStartHost(context.Background(), host.HerdrCore)
			for i := 0; i < 2; i++ {
				n.claudeV.set(tc.shell) // the node.info write, including a fresh empty result
				plugins := n.claudeLoadsPlugins(ctx)
				if plugins != tc.plugins {
					t.Fatalf("after shell refresh %d: plugins=%v, want %v (native probes=%d)", i, plugins, tc.plugins, probes)
				}
				command := n.claudeCommandLine(claudeLaunch{Launcher: "claude", Plugins: plugins}, "--session-id "+sidA, shellQuote)
				if strings.Contains(command, " --plugin-dir ") != tc.plugins {
					t.Fatalf("plugin flag does not follow native CLI support: %s", command)
				}
			}
			if probes != 1 {
				t.Fatalf("native probes=%d, want one cached probe across shell refreshes", probes)
			}
			if got := n.claudeV.cached(); got != tc.shell {
				t.Fatalf("native probe changed shell cache: %q", got)
			}
		})
	}
}
