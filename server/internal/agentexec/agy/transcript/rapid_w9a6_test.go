package transcript_test

// Trigger-based property checks for the W9-A6 read boundaries sunk into
// transcript. No time.Sleep; the checks are over pure step/identity rules.

import (
	"reflect"
	"sort"
	"testing"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"pgregory.net/rapid"
)

func TestRapidOwnStepsCopiesTruncatedFields(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(t, "steps")
		original := make([]agytranscript.AgyStep, n)
		for i := range original {
			s := agytranscript.NewAgyStep()
			s.SetSeq(i)
			s.SetTruncatedFields([]string{"content", "thinking"})
			original[i] = *s
		}
		own := agytranscript.OwnSteps(original)
		if len(own) != n {
			t.Fatalf("OwnSteps len %d want %d", len(own), n)
		}
		// Mutating the copy's truncated fields must not reach the original.
		own[0].SetTruncatedFields([]string{"error"})
		if got := original[0].TruncatedFields(); !reflect.DeepEqual(got, []string{"content", "thinking"}) {
			t.Fatalf("original truncated fields mutated: %v", got)
		}
		// Values still match before the mutation on a second step.
		if n > 1 && own[1].Seq() != original[1].Seq() {
			t.Fatal("OwnSteps changed sequence values")
		}
	})
}

func TestRapidWithScreenErrorsInsertsAtIndexes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seqs := rapid.SliceOfN(rapid.IntRange(0, 50), 1, 20).Draw(t, "seqs")
		sort.Ints(seqs)
		steps := make([]agytranscript.AgyStep, len(seqs))
		for i, seq := range seqs {
			s := agytranscript.NewAgyStep()
			s.SetSeq(seq)
			steps[i] = *s
		}
		errSeq := rapid.IntRange(0, 60).Draw(t, "errSeq")
		errStep := agytranscript.NewAgyStep()
		errStep.SetSeq(errSeq)
		out := agytranscript.WithScreenErrors(steps, []agytranscript.AgyStep{*errStep})
		// The merged sequence list is non-decreasing and never loses a step.
		if len(out) < len(steps) {
			t.Fatalf("merge lost steps: %d -> %d", len(steps), len(out))
		}
		prev := -1
		for _, s := range out {
			if s.Seq() < prev {
				t.Fatalf("merged sequences not sorted around %d after %d", s.Seq(), prev)
			}
			prev = s.Seq()
		}
	})
}

func TestRapidSameExportNilIdentity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		if !agytranscript.SameExport(nil, nil) {
			t.Fatal("nil/nil must be the same export identity")
		}
	})
}
