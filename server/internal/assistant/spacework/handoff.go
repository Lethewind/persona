package spacework

import (
	"context"
	"slices"
)

// Handoff is the resolved space evidence for one composite machine/session hand-off ref. It is a
// value with unexported fields; the root adapter reads it through the accessors.
type Handoff struct {
	space  string
	known  bool
	spaces []string
}

// Space is the deterministic first/representative space of the resolved set.
func (h Handoff) Space() string { return h.space }

// Known reports whether any evidence (a note, a leader link or a live run) told the ref.
func (h Handoff) Known() bool { return h.known }

// Spaces is the de-duplicated, sorted union of every evidence space; the caller judges all of them
// so one hidden space blocks however another reads.
func (h Handoff) Spaces() []string { return h.spaces }

// ResolveHandoffs merges the exact persisted notes (notes) with the leader directory/run evidence
// (leaders) for every composite ref id -> (machine, session). It batches the note read once. A note
// read error is not swallowed: a pair with no authoritative non-empty cached note stays unknown even
// when the leader reports a visible directory, so a failed read can never release a hidden receipt.
func ResolveHandoffs(ctx context.Context, refs map[string][2]string, notes func(context.Context, [][2]string) (map[[2]string]string, error), leaders func(context.Context, string, string) ([]string, bool)) map[string]Handoff {
	pairs := make([][2]string, 0, len(refs))
	for _, k := range refs {
		pairs = append(pairs, k)
	}
	noted, noteErr := notes(ctx, pairs)
	out := make(map[string]Handoff, len(refs))
	for id, k := range refs {
		leader, known := leaders(ctx, k[0], k[1])
		sp, notedOK := noted[k]
		spaces, known := HandoffSpaces(sp, notedOK, leader, known)
		if noteErr != nil && !(notedOK && sp != "") {
			// The exact read failed and this pair has no authoritative non-empty note. Leader
			// evidence is only an out-of-space visible directory here; keep the ref unknown so
			// the caller's fail-closed gate blocks it. The merged spaces stay for hidden judging.
			known = false
		}
		out[id] = Handoff{space: spaces[0], known: known, spaces: spaces}
	}
	return out
}

// HandoffSpaces merges every evidence source for one composite machine/session hand-off target: the
// exact durable noted space (notedOK, with noted possibly "" for the assistant's own) and the
// directory/run spaces a leader ref's links and live listing told (leader, leaderKnown). It returns
// the deterministic sorted, de-duplicated union and whether any source told the ref.
//
// Every space is retained so the caller's policy judges all of them: one hidden space blocks the
// ref however an empty or out-of-space later list reads. A present note, even "", makes the ref
// known; with no note and no leader evidence the result stays unknown so the read fails closed.
func HandoffSpaces(noted string, notedOK bool, leader []string, leaderKnown bool) ([]string, bool) {
	known := leaderKnown
	spaces := slices.Clone(leader)
	if notedOK {
		known = true
		spaces = append(spaces, noted)
	}
	slices.Sort(spaces)
	spaces = slices.Compact(spaces)
	// The empty (assistant-own) marker sorts first, which would make Space() report "" even when a
	// durable non-empty space is present. Keep every space for policy judging but move the empty
	// marker last so the representative is the first real (deterministic) space.
	if len(spaces) > 1 && spaces[0] == "" {
		nonEmpty := slices.Clone(spaces[1:])
		spaces = append(nonEmpty, "")
	}
	if len(spaces) == 0 {
		spaces = []string{""}
	}
	return spaces, known
}

// LeaderSpaces decides the space set a task-leader composite ref tells from its gathered evidence.
// cwdSpaces are the SpaceAt directories of matching agent cwds; kept says a matching agent had a
// non-empty cwd even when that directory is outside every track. run reports the live run's space
// and whether it was found/read. The slice is always non-empty; one hidden link blocks the ref.
func LeaderSpaces(cwdSpaces []string, kept bool, run func() (space string, found bool, err error)) ([]string, bool) {
	if len(cwdSpaces) > 0 {
		slices.Sort(cwdSpaces)
		return cwdSpaces, true
	}
	if kept {
		return []string{""}, true
	}
	space, found, err := run()
	if err != nil {
		return []string{""}, false
	}
	if found {
		return []string{space}, true
	}
	return []string{""}, false
}
