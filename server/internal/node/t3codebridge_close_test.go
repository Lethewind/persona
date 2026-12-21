//go:build !node_shard || node_t3codebridge

package node

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Closing a T3 Code thread archives it. T3 Code takes that from the bridge's own session only for a thread within its
// ceiling (approval-required); a thread in full access, T3 Code's default and so most threads Persona starts, is
// archived with a full-access session signed in for that close and revoked after it, as a stop is. When that sign-in
// fails, the close says to archive the thread in T3 Code.
func TestT3CodeFullAccessThreadClosedFromPersona(t *testing.T) {
	f := newFakeT3Code(t) // thr-1 in full access, thr-2 at approval-required

	// The bridge's own session: T3 Code refuses it the archive of the full-access thread.
	own := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	ctx := context.Background()
	if err := own.InitializeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	if err := own.CallForTest(ctx, "t3_thread_organize", map[string]any{"threadId": "thr-1", "action": "archive"}, nil); !t3codeEscalationDeniedForTest(err) {
		t.Fatalf("archiving with the bridge's session: %v, want runtime_mode_escalation_denied", err)
	}
	own.CloseForTest()

	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "T3 Code threads listed", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].SessionID != "" && m["t3code-thr-2"].SessionID != ""
	})

	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "t3code-thr-2"}); err != nil {
		t.Fatalf("closing the approval-required thread: %v", err)
	}
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatalf("closing the full-access thread: %v", err)
	}
	f.mu.Lock()
	if want := []string{"thr-2 archive", "thr-1 archive"}; !slices.Equal(f.archived, want) {
		t.Errorf("archived = %q, want %q", f.archived, want)
	}
	if want := []string{"t3_thread_organize archive thr-1"}; !slices.Equal(f.fullCalls, want) {
		t.Errorf("full-access calls = %q, want %q: the approval-required thread goes with the bridge's own session", f.fullCalls, want)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona close ") {
		t.Errorf("pairings = %q, want one sign-in, for the close", f.pairings)
	}
	if len(f.revoked) == 0 || len(f.full) != 0 {
		t.Errorf("revoked = %q, full-access sessions left = %d: want the close's session revoked", f.revoked, len(f.full))
	}
	// A T3 Code that cannot sign in at full access: the close is refused with what to do instead.
	f.noPairing = true
	f.mu.Unlock()
	_, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "t3code-thr-1"})
	if err == nil || !strings.Contains(err.Error(), "请在 T3 Code 里归档它") {
		t.Fatalf("closing with no full-access sign-in: %v, want the line saying to archive it in T3 Code", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.archived) != 2 {
		t.Errorf("archived = %q after the refused close", f.archived)
	}
}
