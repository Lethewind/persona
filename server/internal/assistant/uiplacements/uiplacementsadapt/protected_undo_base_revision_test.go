package uiplacementsadapt

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestProtectedUndoRequiresPatchBaseRevision pins the patch top-level base-revision contract for the singleton-undo
// branch, which bypasses decoder/Decide. Both an omitted and a stale top-level revision must fail closed with the
// same revision_conflict+reread rejection and return no write candidate, even when the per-operation revision is
// correct.
func TestProtectedUndoRequiresPatchBaseRevision(t *testing.T) {
	rec := puRecommendation(t)
	seed := puJSON(t, puSeedMap(t))
	adopted, err := Patch(Record{Stored: seed}, rec, puAdoptionPatch("layout-a"), "layout-b")
	if err != nil || adopted.Rejection != nil {
		t.Fatalf("legal adoption failed: err=%v rejection=%+v", err, adopted.Rejection)
	}

	cases := []struct {
		name   string
		modify func(assistantwire.UIPlacementPatch) assistantwire.UIPlacementPatch
	}{
		{
			name: "omitted top-level revision",
			modify: func(p assistantwire.UIPlacementPatch) assistantwire.UIPlacementPatch {
				p.Revision = ""
				return p
			},
		},
		{
			name: "stale top-level revision",
			modify: func(p assistantwire.UIPlacementPatch) assistantwire.UIPlacementPatch {
				// The op revision still matches the current row; only the patch base is behind.
				p.Revision = "layout-a"
				return p
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			patch := tc.modify(puUndoPatch("layout-b"))
			if patch.Operations[0].Revision != "layout-b" {
				t.Fatalf("test setup expected a correct op revision, got %q", patch.Operations[0].Revision)
			}
			result, err := Patch(adopted, rec, patch, "layout-c")
			if err != nil {
				t.Fatal(err)
			}
			puAssertConflict(t, result, tc.name)
			if result.Stored != nil || result.Receipt != nil {
				t.Fatalf("%s: conflict must return no write candidate, got stored=%d receipt=%v",
					tc.name, len(result.Stored), result.Receipt != nil)
			}
		})
	}
}
