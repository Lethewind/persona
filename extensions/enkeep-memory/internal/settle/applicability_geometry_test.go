package settle

import "testing"

func flipRelation(rel placeRelation) placeRelation {
	switch rel {
	case placeRelAncestor:
		return placeRelDescendant
	case placeRelDescendant:
		return placeRelAncestor
	default:
		return rel
	}
}

func relName(rel placeRelation) string {
	switch rel {
	case placeRelEqual:
		return "equal"
	case placeRelAncestor:
		return "ancestor"
	case placeRelDescendant:
		return "descendant"
	case placeRelConflict:
		return "conflict"
	case placeRelUnknown:
		return "unknown"
	default:
		return "invalid"
	}
}

// TestPlaceGeometryTruthTable pins the basic place-line geometry primitives in
// applicability_place.go across a full truth table: system (same/different/
// empty), space (same/different/missing-one-side), project (same/different/
// missing), task (same/different/missing), main conversation, coarse/unlocated
// sessions, and unlocated vs main-root evidence. Every row also asserts exact
// anti-symmetry and the 3-way partition (sameLine / conflict / unknown).
func TestPlaceGeometryTruthTable(t *testing.T) {
	mainRootsPersona := map[string]bool{SystemPersona: true}
	noMainRoots := map[string]bool{}

	// Constructors for all canonical node flavors.
	sysUnknownEmpty := explicitPlaceNode(Place{})
	sysUnknownProj := explicitPlaceNode(Place{Project: "project-alpha"})
	mainSess := sessionPlaceNode(SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true})
	mainSessWithSpace := sessionPlaceNode(SessionFacts{Place: Place{System: SystemPersona, Space: "main"}, MainConversation: true})
	mainSessCustomSpace := sessionPlaceNode(SessionFacts{Place: Place{System: SystemPersona, Space: "hq"}, MainConversation: true})
	mainSessEmptySys := sessionPlaceNode(SessionFacts{Place: Place{}, MainConversation: true})
	coarseSess := sessionPlaceNode(SessionFacts{Place: Place{System: SystemPersona}, MainConversation: false})
	coarseForeignSess := sessionPlaceNode(SessionFacts{Place: Place{System: "legacy-archive"}, MainConversation: false})
	evMainRoot := usedPlaceNode(Place{System: SystemPersona}, mainRootsPersona)
	evUnlocated := usedPlaceNode(Place{System: SystemPersona}, noMainRoots)
	evUnlocatedForeign := usedPlaceNode(Place{System: "legacy-archive"}, noMainRoots)
	explicitSysRoot := explicitPlaceNode(Place{System: SystemPersona})
	explicitForeignRoot := explicitPlaceNode(Place{System: "legacy-archive"})

	spaceWork := explicitPlaceNode(Place{System: SystemPersona, Space: "work"})
	spaceLife := explicitPlaceNode(Place{System: SystemPersona, Space: "life"})
	projAlpha := explicitPlaceNode(Place{System: SystemPersona, Project: "project-alpha"})
	projBeta := explicitPlaceNode(Place{System: SystemPersona, Project: "project-beta"})
	workAlpha := explicitPlaceNode(Place{System: SystemPersona, Space: "work", Project: "project-alpha"})
	lifeAlpha := explicitPlaceNode(Place{System: SystemPersona, Space: "life", Project: "project-alpha"})
	workBeta := explicitPlaceNode(Place{System: SystemPersona, Space: "work", Project: "project-beta"})
	task1 := explicitPlaceNode(Place{System: SystemPersona, Task: "agents/1"})
	task2 := explicitPlaceNode(Place{System: SystemPersona, Task: "agents/2"})
	workTask1 := explicitPlaceNode(Place{System: SystemPersona, Space: "work", Task: "agents/1"})
	lifeTask1 := explicitPlaceNode(Place{System: SystemPersona, Space: "life", Task: "agents/1"})
	alphaTask1 := explicitPlaceNode(Place{System: SystemPersona, Project: "project-alpha", Task: "agents/1"})
	alphaTask2 := explicitPlaceNode(Place{System: SystemPersona, Project: "project-alpha", Task: "agents/2"})
	workAlphaTask1 := explicitPlaceNode(Place{System: SystemPersona, Space: "work", Project: "project-alpha", Task: "agents/1"})
	foreignAlpha := explicitPlaceNode(Place{System: "legacy-archive", Project: "project-alpha"})
	foreignWorkAlpha := explicitPlaceNode(Place{System: "legacy-archive", Space: "work", Project: "project-alpha"})

	// Verify placeKnownDepth on every flavor.
	depthCases := []struct {
		name string
		node placeNode
		want int
	}{
		{"empty-place", sysUnknownEmpty, placeDepthSystemUnknown},
		{"empty-system-with-project", sysUnknownProj, placeDepthSystemUnknown},
		{"main-empty-system", mainSessEmptySys, placeDepthSystemUnknown},
		{"main-session", mainSess, placeDepthSystemOnly},
		{"main-session-with-space", mainSessWithSpace, placeDepthSystemOnly},
		{"coarse-session", coarseSess, placeDepthSystemOnly},
		{"unlocated-evidence", evUnlocated, placeDepthSystemOnly},
		{"main-root-evidence", evMainRoot, placeDepthSystemOnly},
		{"space", spaceWork, placeDepthSpace},
		{"project", projAlpha, placeDepthProject},
		{"space+project", workAlpha, placeDepthProject},
		{"task-only", task1, placeDepthTask},
		{"full-path", workAlphaTask1, placeDepthTask},
	}
	for _, dc := range depthCases {
		if got := placeKnownDepth(dc.node); got != dc.want {
			t.Errorf("placeKnownDepth(%s) = %d, want %d", dc.name, got, dc.want)
		}
	}

	rows := []struct {
		name       string
		a, b       placeNode
		wantSysRel placeSystemRel
		wantRel    placeRelation
	}{
		// --- System: empty / unknown ---
		{"empty-vs-empty", sysUnknownEmpty, sysUnknownEmpty, placeSysUnknown, placeRelUnknown},
		{"empty-vs-persona-proj", sysUnknownEmpty, projAlpha, placeSysUnknown, placeRelUnknown},
		{"empty-sys-proj-vs-same-proj", sysUnknownProj, projAlpha, placeSysUnknown, placeRelUnknown},
		{"empty-sys-proj-vs-main", sysUnknownProj, mainSess, placeSysUnknown, placeRelUnknown},
		{"main-empty-sys-vs-proj", mainSessEmptySys, projAlpha, placeSysUnknown, placeRelUnknown},

		// --- System: different (hard boundary) ---
		{"foreign-proj-vs-persona-proj-same-name", foreignAlpha, projAlpha, placeSysDifferent, placeRelConflict},
		{"foreign-work-alpha-vs-work-alpha", foreignWorkAlpha, workAlpha, placeSysDifferent, placeRelConflict},
		{"foreign-proj-vs-persona-main", foreignAlpha, mainSess, placeSysDifferent, placeRelConflict},
		{"foreign-proj-vs-persona-coarse", foreignAlpha, coarseSess, placeSysDifferent, placeRelConflict},
		{"foreign-root-vs-persona-root", explicitForeignRoot, explicitSysRoot, placeSysDifferent, placeRelConflict},
		{"foreign-unlocated-ev-vs-persona-proj", evUnlocatedForeign, projAlpha, placeSysDifferent, placeRelConflict},
		{"foreign-coarse-vs-persona-coarse", coarseForeignSess, coarseSess, placeSysDifferent, placeRelConflict},

		// --- Main conversation / SystemRoot ---
		{"main-vs-main", mainSess, mainSess, placeSysSame, placeRelEqual},
		{"main-space-main-vs-main", mainSessWithSpace, mainSess, placeSysSame, placeRelEqual},
		{"main-custom-space-vs-work-alpha", mainSessCustomSpace, workAlpha, placeSysSame, placeRelAncestor},
		{"main-space-main-vs-work-alpha", mainSessWithSpace, workAlpha, placeSysSame, placeRelAncestor},
		{"main-vs-space-work", mainSess, spaceWork, placeSysSame, placeRelAncestor},
		{"main-vs-proj-alpha", mainSess, projAlpha, placeSysSame, placeRelAncestor},
		{"main-vs-task1", mainSess, task1, placeSysSame, placeRelAncestor},
		{"main-vs-coarse-sess", mainSess, coarseSess, placeSysSame, placeRelAncestor},
		{"main-vs-unlocated-ev", mainSess, evUnlocated, placeSysSame, placeRelAncestor},
		{"ev-main-root-vs-main", evMainRoot, mainSess, placeSysSame, placeRelEqual},
		{"ev-main-root-vs-work-alpha", evMainRoot, workAlpha, placeSysSame, placeRelAncestor},
		{"ev-main-root-vs-coarse-sess", evMainRoot, coarseSess, placeSysSame, placeRelAncestor},
		{"explicit-sys-root-vs-coarse-sess", explicitSysRoot, coarseSess, placeSysSame, placeRelAncestor},

		// --- Coarse / unlocated sessions & unlocated evidence ---
		{"coarse-vs-coarse", coarseSess, coarseSess, placeSysSame, placeRelUnknown},
		{"coarse-vs-space-work", coarseSess, spaceWork, placeSysSame, placeRelUnknown},
		{"coarse-vs-proj-alpha", coarseSess, projAlpha, placeSysSame, placeRelUnknown},
		{"coarse-vs-work-alpha", coarseSess, workAlpha, placeSysSame, placeRelUnknown},
		{"coarse-vs-task1", coarseSess, task1, placeSysSame, placeRelUnknown},
		{"ev-unlocated-vs-main", evUnlocated, mainSess, placeSysSame, placeRelDescendant},
		{"ev-unlocated-vs-coarse", evUnlocated, coarseSess, placeSysSame, placeRelUnknown},
		{"ev-unlocated-vs-proj-alpha", evUnlocated, projAlpha, placeSysSame, placeRelUnknown},
		{"ev-unlocated-vs-task1", evUnlocated, task1, placeSysSame, placeRelUnknown},
		{"ev-unlocated-vs-ev-unlocated", evUnlocated, evUnlocated, placeSysSame, placeRelUnknown},

		// --- Space level: same / different / missing one side ---
		{"space-same", spaceWork, spaceWork, placeSysSame, placeRelEqual},
		{"space-diff", spaceWork, spaceLife, placeSysSame, placeRelConflict},
		{"space-work-vs-work-alpha", spaceWork, workAlpha, placeSysSame, placeRelAncestor},
		{"space-work-vs-work-task1", spaceWork, workTask1, placeSysSame, placeRelAncestor},
		{"space-work-vs-work-alpha-task1", spaceWork, workAlphaTask1, placeSysSame, placeRelAncestor},
		{"space-life-vs-work-alpha", spaceLife, workAlpha, placeSysSame, placeRelConflict},
		{"space-life-vs-proj-alpha-missing-space", spaceLife, projAlpha, placeSysSame, placeRelUnknown},
		{"space-work-vs-proj-alpha-missing-space", spaceWork, projAlpha, placeSysSame, placeRelUnknown},
		{"space-work-vs-task1-missing-space", spaceWork, task1, placeSysSame, placeRelUnknown},

		// --- Project level: same / different / missing one side (including missing middle Space bridge) ---
		{"proj-same", projAlpha, projAlpha, placeSysSame, placeRelEqual},
		{"proj-diff", projAlpha, projBeta, placeSysSame, placeRelConflict},
		{"work-alpha-vs-alpha-bridge", workAlpha, projAlpha, placeSysSame, placeRelEqual},
		{"work-alpha-vs-alpha-task1-bridge", workAlpha, alphaTask1, placeSysSame, placeRelAncestor},
		{"alpha-vs-work-alpha-task1-bridge", projAlpha, workAlphaTask1, placeSysSame, placeRelAncestor},
		{"work-alpha-vs-life-alpha-space-conflict", workAlpha, lifeAlpha, placeSysSame, placeRelConflict},
		{"work-alpha-vs-work-beta-proj-conflict", workAlpha, workBeta, placeSysSame, placeRelConflict},
		{"proj-alpha-vs-alpha-task1", projAlpha, alphaTask1, placeSysSame, placeRelAncestor},
		{"proj-alpha-vs-task1-missing-proj", projAlpha, task1, placeSysSame, placeRelUnknown},
		{"work-alpha-vs-work-task1-missing-proj", workAlpha, workTask1, placeSysSame, placeRelUnknown},
		{"work-alpha-vs-task1-missing-space-proj", workAlpha, task1, placeSysSame, placeRelUnknown},
		{"proj-beta-vs-task1-missing-proj", projBeta, task1, placeSysSame, placeRelUnknown},

		// --- Task level: same / different / missing intermediate ---
		{"task-same", task1, task1, placeSysSame, placeRelEqual},
		{"task-diff", task1, task2, placeSysSame, placeRelConflict},
		{"alpha-task1-vs-alpha-task2", alphaTask1, alphaTask2, placeSysSame, placeRelConflict},
		{"work-alpha-task1-vs-task1-bridge", workAlphaTask1, task1, placeSysSame, placeRelEqual},
		{"work-alpha-task1-vs-alpha-task1-bridge", workAlphaTask1, alphaTask1, placeSysSame, placeRelEqual},
		{"work-task1-vs-alpha-task1-bridge", workTask1, alphaTask1, placeSysSame, placeRelEqual},
		{"work-task1-vs-life-task1-space-conflict", workTask1, lifeTask1, placeSysSame, placeRelConflict},
		{"alpha-task1-vs-proj-beta", alphaTask1, projBeta, placeSysSame, placeRelConflict},
	}

	for _, tc := range rows {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if gotSys := placeSystemRelation(tc.a, tc.b); gotSys != tc.wantSysRel {
				t.Errorf("placeSystemRelation = %d, want %d", gotSys, tc.wantSysRel)
			}
			got := placeCompare(tc.a, tc.b)
			if got != tc.wantRel {
				t.Fatalf("placeCompare(a,b) = %s, want %s", relName(got), relName(tc.wantRel))
			}

			// Exact anti-symmetry: swapping a and b flips Ancestor <-> Descendant.
			gotRev := placeCompare(tc.b, tc.a)
			if wantRev := flipRelation(tc.wantRel); gotRev != wantRev {
				t.Errorf("anti-symmetry violated: placeCompare(b,a) = %s, want %s", relName(gotRev), relName(wantRev))
			}

			// Derived predicates must agree with placeCompare.
			wantCoversAB := tc.wantRel == placeRelEqual || tc.wantRel == placeRelAncestor
			if placeCovers(tc.a, tc.b) != wantCoversAB {
				t.Errorf("placeCovers(a,b) = %v, want %v", placeCovers(tc.a, tc.b), wantCoversAB)
			}
			wantCoversBA := tc.wantRel == placeRelEqual || tc.wantRel == placeRelDescendant
			if placeCovers(tc.b, tc.a) != wantCoversBA {
				t.Errorf("placeCovers(b,a) = %v, want %v", placeCovers(tc.b, tc.a), wantCoversBA)
			}
			sameLine := placeSameLine(tc.a, tc.b)
			conflict := placeConflicts(tc.a, tc.b)
			unknown := placeIndeterminate(tc.a, tc.b)

			// Exact 3-way partition: exactly one of sameLine, conflict, unknown holds.
			count := 0
			if sameLine {
				count++
			}
			if conflict {
				count++
			}
			if unknown {
				count++
			}
			if count != 1 {
				t.Errorf("3-way partition violated: sameLine=%v conflict=%v unknown=%v", sameLine, conflict, unknown)
			}
			if sameLine != (wantCoversAB || wantCoversBA) {
				t.Errorf("placeSameLine = %v, want %v", sameLine, wantCoversAB || wantCoversBA)
			}
		})
	}
}
