//go:build !node_shard || node_claude

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
)

func TestScopedOfflineSendDoesNotInspectOrOpenDesktop(t *testing.T) {
	n, home := testNode(t)
	n.sessionScope = &nodeSessionScope{dir: t.TempDir()}
	n.home = home
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string {
		t.Fatal("a scoped send inspected the user's desktop profile")
		return nil
	}))
	t.Cleanup(desktop.OverrideOpenLinkForTest(func(context.Context, string) error {
		t.Fatal("a scoped send opened the user's desktop app")
		return nil
	}))
	opens := claudeDesktopOpens
	t.Cleanup(func() { claudeDesktopOpens = opens })
	claudeDesktopOpens = true // exercise the scope gate even where desktop opens default off (Linux)
	if n.desktopSession(sidA) {
		t.Fatal("a scoped session was classified through the global desktop index")
	}
	if handled, err := n.sendThroughDesktopApp(context.Background(), sidA, "continue", nil); handled || err != nil {
		t.Fatalf("a scoped offline send must remain on its regular route: handled=%v, err=%v", handled, err)
	}
	n.sessionScope, claudeDesktopOpens = nil, false // the same where the app cannot be opened in the background
	if handled, err := n.sendThroughDesktopApp(context.Background(), sidA, "continue", nil); handled || err != nil {
		t.Fatalf("a send without the app must remain on its regular route: handled=%v, err=%v", handled, err)
	}
}
