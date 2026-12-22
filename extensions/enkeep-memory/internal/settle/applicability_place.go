package settle

// This file defines the place-line geometry primitives for applicability
// matching. Every place-matching consumer in the package - positive constraint
// matching, exclusion coverage and lift, per-session citation suppression,
// unverified-place marking, and correction-replay ancestor overrides - calls
// only this small set of primitives instead of re-deriving coordinate rules.
//
// The place line runs wide to narrow across four levels:
//
//	level 0: system
//	level 1: space
//	level 2: project (or workspace)
//	level 3: task (one task/session/unit ref)
//
// Two distinct systems have no common ancestor. Within one system, a node has
// one of four well-defined kinds:
//
//   - placeKindSystemUnknown: system is empty. Never confirms a match, never
//     confirms a conflict, never excludes, never suppresses citations, and
//     always yields placeRelUnknown so uncertainty is surfaced.
//   - placeKindSystemRoot: known system top layer (a main-conversation session,
//     true main-conversation evidence, or an explicit system-level constraint/
//     exclusion/widening). Covers every node in the same system and ignores any
//     main-space slug.
//   - placeKindUnlocated: known system, unknown sub-location (a non-main coarse
//     session with system only, unlocated non-main evidence without ref, or a
//     bare seed origin). Conflicts with any other system, is covered by the
//     same system's SystemRoot, covers nothing, and is placeRelUnknown against
//     same-system concrete or unlocated nodes.
//   - placeKindConcrete: known system with at least one non-empty coordinate in
//     levels 1..3.
//
// Missing-level semantics between two same-system concrete nodes a and b:
//
//  1. Conflict check: if any level i in {1, 2, 3} is non-empty on BOTH sides
//     and ca[i] != cb[i], the relation is placeRelConflict. A level missing on
//     one side never conflicts by itself.
//  2. Coverage check: let la and lb be the finest non-empty levels (1..3).
//     Node a covers b iff la <= lb AND cb[la] == ca[la] (with no conflict on
//     any level). This bridges a missing middle Space (e.g. {persona, work,
//     alpha} covers {persona, "", alpha, t1}) while preventing unrelated
//     cross-layer coverage ({persona, life} does NOT cover {persona, alpha};
//     {persona, alpha} does NOT cover {persona, t1}; {persona, beta} does NOT
//     cover {persona, t1}).
//  3. Partition:
//     - a covers b && b covers a  -> placeRelEqual
//     - a covers b && !b covers a -> placeRelAncestor
//     - !a covers b && b covers a -> placeRelDescendant
//     - neither covers the other  -> placeRelUnknown (same system, no conflict,
//       each side names a layer the other omits; caller carries and marks
//       place_unverified rather than hiding or suppressing citations).

// placeKind classifies what is known about a place node's position.
type placeKind int

const (
	placeKindSystemUnknown placeKind = iota
	placeKindSystemRoot
	placeKindUnlocated
	placeKindConcrete
)

// placeKnownLevel describes how deeply a place node's position is known.
const (
	placeDepthSystemUnknown = -2
	placeDepthSystemOnly    = 0
	placeDepthSpace         = 1
	placeDepthProject       = 2
	placeDepthTask          = 3
)

// placeNode is the normalized internal representation of one position on the
// place line.
type placeNode struct {
	kind   placeKind
	coords [4]string // normalized [system, space, project, task]
}

// placeSystemRel is the system-level relationship between two place nodes.
type placeSystemRel int

const (
	placeSysUnknown placeSystemRel = iota
	placeSysSame
	placeSysDifferent
)

// placeRelation is the exact, mutually exclusive and exhaustive geometric
// relationship between two place nodes (a relative to b).
type placeRelation int

const (
	placeRelEqual      placeRelation = iota // confirmed same node (a covers b and b covers a)
	placeRelAncestor                        // a is strictly above b on the same line
	placeRelDescendant                      // a is strictly below b on the same line
	placeRelConflict                        // proven disjoint (different systems or conflicting level)
	placeRelUnknown                         // indeterminate (empty system, unlocated, or missing cross-layer coords)
)

// placeCoords returns normalized coordinates in level order
// [system, space, project, task].
func placeCoords(p Place) [4]string {
	return [4]string{
		normCoord(p.System),
		normCoord(p.Space),
		normCoord(p.Project),
		normCoord(p.Task),
	}
}

// finestLevel returns the index of the finest non-empty coordinate
// (0=system .. 3=task), or -1 when all coordinates are empty.
func finestLevel(c [4]string) int {
	for i := 3; i >= 0; i-- {
		if c[i] != "" {
			return i
		}
	}
	return -1
}

// sessionPlaceNode projects SessionFacts onto a placeNode.
//   - Empty system -> placeKindSystemUnknown (even if MainConversation is set).
//   - MainConversation -> placeKindSystemRoot (checks system only; a
//     configured main space slug never conflicts with business spaces).
//   - Non-main with system only -> placeKindUnlocated.
//   - Non-main with any space/project/task -> placeKindConcrete.
func sessionPlaceNode(f SessionFacts) placeNode {
	c := placeCoords(f.Place)
	if c[0] == "" {
		return placeNode{kind: placeKindSystemUnknown, coords: c}
	}
	if f.MainConversation {
		return placeNode{kind: placeKindSystemRoot, coords: [4]string{c[0], "", "", ""}}
	}
	if c[1] == "" && c[2] == "" && c[3] == "" {
		return placeNode{kind: placeKindUnlocated, coords: [4]string{c[0], "", "", ""}}
	}
	return placeNode{kind: placeKindConcrete, coords: c}
}

// explicitPlaceNode projects an explicit constraint, exclusion, or correction
// target Place onto a placeNode.
//   - Empty system -> placeKindSystemUnknown.
//   - System only -> placeKindSystemRoot (targets the whole system).
//   - Any space/project/task -> placeKindConcrete.
func explicitPlaceNode(p Place) placeNode {
	c := placeCoords(p)
	if c[0] == "" {
		return placeNode{kind: placeKindSystemUnknown, coords: c}
	}
	if c[1] == "" && c[2] == "" && c[3] == "" {
		return placeNode{kind: placeKindSystemRoot, coords: [4]string{c[0], "", "", ""}}
	}
	return placeNode{kind: placeKindConcrete, coords: c}
}

// usedPlaceNode projects a UsedAt origin Place onto a placeNode for citation
// suppression. A system-only origin acts as placeKindSystemRoot ONLY when its
// system is recorded in mainRoots (from true main-conversation evidence or an
// explicit system-level widening); otherwise it is placeKindUnlocated so
// unlocated evidence and bare seed origins never suppress citations.
func usedPlaceNode(p Place, mainRoots map[string]bool) placeNode {
	c := placeCoords(p)
	if c[0] == "" {
		return placeNode{kind: placeKindSystemUnknown, coords: c}
	}
	if c[1] == "" && c[2] == "" && c[3] == "" {
		if mainRoots[c[0]] {
			return placeNode{kind: placeKindSystemRoot, coords: [4]string{c[0], "", "", ""}}
		}
		return placeNode{kind: placeKindUnlocated, coords: [4]string{c[0], "", "", ""}}
	}
	return placeNode{kind: placeKindConcrete, coords: c}
}

// placeKnownDepth returns how deeply n is known:
// placeDepthSystemUnknown (-2), placeDepthSystemOnly (0),
// placeDepthSpace (1), placeDepthProject (2), or placeDepthTask (3).
func placeKnownDepth(n placeNode) int {
	if n.kind == placeKindSystemUnknown {
		return placeDepthSystemUnknown
	}
	if n.kind == placeKindSystemRoot || n.kind == placeKindUnlocated {
		return placeDepthSystemOnly
	}
	return finestLevel(n.coords)
}

// placeSystemRelation reports whether two nodes belong to the same non-empty
// system, different non-empty systems, or cannot be compared because either
// system is unknown.
func placeSystemRelation(a, b placeNode) placeSystemRel {
	if a.kind == placeKindSystemUnknown || b.kind == placeKindSystemUnknown {
		return placeSysUnknown
	}
	if a.coords[0] == "" || b.coords[0] == "" {
		return placeSysUnknown
	}
	if a.coords[0] == b.coords[0] {
		return placeSysSame
	}
	return placeSysDifferent
}

// placeCompare computes the exact geometric relationship between a and b.
// It is strictly anti-symmetric: swapping (a, b) swaps Ancestor <-> Descendant
// and preserves Equal, Conflict, and Unknown.
func placeCompare(a, b placeNode) placeRelation {
	switch placeSystemRelation(a, b) {
	case placeSysDifferent:
		return placeRelConflict
	case placeSysUnknown:
		return placeRelUnknown
	}

	// Same non-empty system. Check SystemRoot first: it is the top of the tree
	// and sits above every other node in the same system.
	if a.kind == placeKindSystemRoot && b.kind == placeKindSystemRoot {
		return placeRelEqual
	}
	if a.kind == placeKindSystemRoot {
		return placeRelAncestor
	}
	if b.kind == placeKindSystemRoot {
		return placeRelDescendant
	}

	// Neither is SystemRoot. An unlocated node has unknown sub-coordinates: it
	// neither covers nor conflicts with any same-system concrete/unlocated node.
	if a.kind == placeKindUnlocated || b.kind == placeKindUnlocated {
		return placeRelUnknown
	}

	// Both are concrete nodes in the same system.
	for i := 1; i < 4; i++ {
		if a.coords[i] != "" && b.coords[i] != "" && a.coords[i] != b.coords[i] {
			return placeRelConflict
		}
	}
	la := finestLevel(a.coords)
	lb := finestLevel(b.coords)
	if la <= 0 || lb <= 0 {
		return placeRelUnknown
	}
	aCoversB := la <= lb && b.coords[la] == a.coords[la]
	bCoversA := lb <= la && a.coords[lb] == b.coords[lb]
	switch {
	case aCoversB && bCoversA:
		return placeRelEqual
	case aCoversB:
		return placeRelAncestor
	case bCoversA:
		return placeRelDescendant
	default:
		return placeRelUnknown
	}
}

// placeCovers reports whether a is proven to be at b or an ancestor of b.
func placeCovers(a, b placeNode) bool {
	rel := placeCompare(a, b)
	return rel == placeRelEqual || rel == placeRelAncestor
}

// placeSameLine reports whether a and b are proven to lie on the same line
// (one is at or an ancestor of the other).
func placeSameLine(a, b placeNode) bool {
	rel := placeCompare(a, b)
	return rel == placeRelEqual || rel == placeRelAncestor || rel == placeRelDescendant
}

// placeConflicts reports whether positive evidence proves a and b are disjoint.
func placeConflicts(a, b placeNode) bool {
	return placeCompare(a, b) == placeRelConflict
}

// placeIndeterminate reports whether neither same-line nor conflict is proven.
func placeIndeterminate(a, b placeNode) bool {
	return placeCompare(a, b) == placeRelUnknown
}
