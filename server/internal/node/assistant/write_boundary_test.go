package assistant

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Even an affirmative answer must never override a read-only session or
// reopen a confirmation that has already been continued.
func TestWriteBoundaryRejectsPlanAndContinuationBeforeAsking(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "assistant")
	boundary := writeboundary.New(writeboundary.ModeConfirm, home, []string{root})
	decision := boundary.CheckPaths(root, []string{filepath.Join(root, "..", "outside.txt")})
	if decision.Action() != writeboundary.Confirm {
		t.Fatalf("expected a confirmation for an escaping path, got %+v", decision)
	}
	ask := func(context.Context, proto.Interaction) (proto.Resolution, bool, error) {
		t.Error("a restricted write reached the permission prompt")
		return proto.Resolution{Allow: proto.Bool(true)}, true, nil
	}
	for _, tc := range []struct{ mode, continuation string }{{proto.ModePlan, ""}, {proto.ModeBypass, "already-asked"}} {
		res, handled, err := ResolveWrite(t.Context(), proto.Interaction{ContinueApprovalID: proto.ApprovalID(tc.continuation)}, decision, tc.mode, ask)
		if err != nil || !handled || res.Allow == nil || *res.Allow || res.Reason != WriteBoundaryReason || res.Message != decision.Reason() {
			t.Errorf("mode %q continuation %q: resolution=%+v handled=%v err=%v", tc.mode, tc.continuation, res, handled, err)
		}
	}
}
