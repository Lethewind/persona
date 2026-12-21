package codexhierarchy_test

import (
	"reflect"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

// referenceResolve is an independent expression of the parent-chain walk the
// node uses: follow parent links with a visited set, fall back to the metadata
// root when a parent is absent, clear the root on a cycle, and copy the reached
// root's whole place. It is written separately from the production core so a
// transcription drift is caught by the differential check.
func referenceResolve(in []proto.Session) []proto.Session {
	out := append([]proto.Session(nil), in...)
	index := map[string]int{}
	for i, s := range out {
		index[s.SessionID] = i
	}
	for i := range out {
		s := &out[i]
		if !s.IsSubagent {
			continue
		}
		seen := map[string]bool{s.SessionID: true}
		parent := s.ParentSessionID
		rootIdx := -1
		metaRoot := s.RootSessionID
		for parent != "" && !seen[parent] {
			seen[parent] = true
			s.RootSessionID = parent
			idx, ok := index[parent]
			if !ok {
				if metaRoot != "" {
					s.RootSessionID = metaRoot
					if j, exists := index[metaRoot]; exists {
						rootIdx = j
					}
				}
				parent = ""
				break
			}
			rootIdx = idx
			parent = out[idx].ParentSessionID
		}
		if parent != "" && seen[parent] {
			s.RootSessionID = ""
		}
		if rootIdx >= 0 {
			r := out[rootIdx]
			s.RepoRoot, s.SpaceID, s.SpaceKind, s.SpaceName, s.SpaceIndex =
				r.RepoRoot, r.SpaceID, r.SpaceKind, r.SpaceName, r.SpaceIndex
			s.SpaceRole, s.ParentSpaceID = r.SpaceRole, r.ParentSpaceID
		}
	}
	return out
}

// TestRapidResolveSessionsForest generates arbitrary parent forests — present
// and missing parent/metadata edges, cycles and non-subagents — and checks the
// core walk against the independent oracle. The walk is the node's single
// index-ordered projection pass, so the property is exact agreement with the
// spec oracle on each generated forest.
func TestRapidResolveSessionsForest(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 14).Draw(rt, "n")
		ids := make([]string, n)
		for i := range n {
			ids[i] = "s" + strconv.Itoa(i)
		}
		sessions := make([]proto.Session, n)
		for i := range n {
			s := proto.Session{
				SessionID:     ids[i],
				IsSubagent:    rapid.Bool().Draw(rt, "sub"),
				SpaceID:       "space-" + strconv.Itoa(rapid.IntRange(0, 3).Draw(rt, "space")),
				SpaceName:     "name-" + strconv.Itoa(rapid.IntRange(0, 3).Draw(rt, "name")),
				SpaceKind:     "kind",
				SpaceIndex:    int32(rapid.IntRange(0, 5).Draw(rt, "idx")),
				SpaceRole:     proto.SessionSpaceOrdinary,
				RepoRoot:      "/repo-" + strconv.Itoa(rapid.IntRange(0, 2).Draw(rt, "repo")),
				ParentSpaceID: "pspace",
			}
			if rapid.Bool().Draw(rt, "has-parent") {
				if rapid.Bool().Draw(rt, "missing-parent") {
					s.ParentSessionID = "gone-" + strconv.Itoa(rapid.IntRange(0, 9).Draw(rt, "gone"))
				} else {
					s.ParentSessionID = ids[rapid.IntRange(0, n-1).Draw(rt, "parent")]
				}
			}
			if rapid.Bool().Draw(rt, "has-meta-root") {
				if rapid.Bool().Draw(rt, "missing-meta") {
					s.RootSessionID = "meta-gone"
				} else {
					s.RootSessionID = ids[rapid.IntRange(0, n-1).Draw(rt, "meta")]
				}
			}
			sessions[i] = s
		}

		want := referenceResolve(sessions)
		got := append([]proto.Session(nil), sessions...)
		codexhierarchy.ResolveSessions(got)
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("ResolveSessions diverged from oracle")
		}

		// Non-subagents are never rewritten.
		for i, s := range sessions {
			if !s.IsSubagent && !reflect.DeepEqual(got[i], s) {
				rt.Fatalf("non-subagent %s rewritten", s.SessionID)
			}
		}
	})
}
