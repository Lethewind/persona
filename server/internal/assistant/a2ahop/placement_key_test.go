package a2ahop

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestPlacementTaskKeyIsSharedWithRootPlacement is the regression guard for a
// context-key split: the launch path stamped the A2A task id under an
// a2ahop-local key type while the root placement bind read the root package's
// own key, so the id was lost. Both sides now share assistantwire.PlacementTaskKey
// (the root aliases its placementTaskKey to it). A value written with the same
// helper the launch uses must be readable with the key the root path reads.
func TestPlacementTaskKeyIsSharedWithRootPlacement(t *testing.T) {
	const taskID = "a2a-task-placement-key"

	ctx := assistantwire.WithPlacementTask(context.Background(), taskID)

	// This is the root beginPlacementBind read, resolved through its alias.
	got, ok := ctx.Value(assistantwire.PlacementTaskKey{}).(string)
	if !ok || got != taskID {
		t.Fatalf("shared placement key read %q (ok=%v), want %q; a2ahop injection would be lost by the root placement path", got, ok, taskID)
	}
	if viaHelper := assistantwire.PlacementTaskFromContext(ctx); viaHelper != taskID {
		t.Fatalf("PlacementTaskFromContext = %q, want %q", viaHelper, taskID)
	}
}
