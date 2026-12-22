package kbhistory

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// conversation is n messages a minute apart, oldest first, positions their indexes; anchors at the given ones.
func conversation(n int, anchors ...int) []history.SourceMessage {
	base := time.Date(2025, 3, 1, 8, 0, 0, 0, time.UTC)
	out := make([]history.SourceMessage, n)
	for i := range out {
		out[i] = history.SourceMessage{ID: fmt.Sprint(i), Position: fmt.Sprint(i), SenderID: "u", SenderName: "某人", Text: fmt.Sprint("消息", i), At: base.Add(time.Duration(i) * time.Minute)}
	}
	for _, a := range anchors {
		out[a].Mine = true
	}
	return out
}

func mine(m history.SourceMessage) bool { return m.Mine }

// expectAnchor is what an anchor import should keep, worked out directly: the indexes within span of an anchor, and
// the omission lines (count, index of the oldest left out) of each gap that borders a kept window.
func expectAnchor(msgs []history.SourceMessage, span int) (kept []int, gaps [][2]int) {
	keep := make([]bool, len(msgs))
	any := false
	for i, m := range msgs {
		if m.Mine {
			any = true
			for j := max(0, i-span); j <= min(len(msgs)-1, i+span); j++ {
				keep[j] = true
			}
		}
	}
	if !any {
		return nil, nil
	}
	for i := 0; i < len(msgs); {
		if keep[i] {
			kept = append(kept, i)
			i++
			continue
		}
		j := i
		for j < len(msgs) && !keep[j] {
			j++
		}
		gaps = append(gaps, [2]int{j - i, i})
		i = j
	}
	return kept, gaps
}

// runAnchor reads msgs backwards in pages of random sizes (each page oldest first, as sources return them) and
// returns everything the filter emitted; with resume, the filter is rebuilt from its JSON state after every page.
func runAnchor(t *testing.T, r *rand.Rand, msgs []history.SourceMessage, span int, resume bool) []history.SourceMessage {
	t.Helper()
	f := newAnchorFilter(mine, span, nil)
	var out []history.SourceMessage
	for end := len(msgs); end > 0; {
		size := 1 + r.Intn(16) // around a position a source returns limit+10, backwards limit+5: never trust a count
		start := max(0, end-size)
		emitted := f.Push(msgs[start:end])
		if !slices.IsSortedFunc(emitted, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
			t.Fatalf("a page's output is not oldest first: %v", emitted)
		}
		out = append(out, emitted...)
		end = start
		if resume {
			raw, err := json.Marshal(f.State())
			if err != nil {
				t.Fatal(err)
			}
			var st history.AnchorFilterState
			if err := json.Unmarshal(raw, &st); err != nil {
				t.Fatal(err)
			}
			f = newAnchorFilter(mine, span, &st)
		}
	}
	return append(out, f.Flush()...)
}

func TestAnchorFilter(t *testing.T) {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	cases := []struct {
		n       int
		span    int
		anchors []int
	}{
		{300, 50, []int{150}},
		{300, 50, []int{100, 160}}, // overlapping windows merge
		{300, 50, []int{100, 201}}, // touching: no gap between
		{300, 50, []int{100, 202}}, // one message between
		{300, 50, []int{0, 299}},   // at both ends
		{300, 50, nil},             // no anchor: nothing at all
		{40, 50, []int{20}},        // shorter than a window
		{1000, 5, []int{3, 500, 504, 990}},
	}
	for i := 0; i < 30; i++ {
		var a []int
		for j := r.Intn(8); j > 0; j-- {
			a = append(a, r.Intn(400))
		}
		cases = append(cases, struct {
			n       int
			span    int
			anchors []int
		}{400, 1 + r.Intn(30), a})
	}
	for _, c := range cases {
		msgs := conversation(c.n, c.anchors...)
		kept, gaps := expectAnchor(msgs, c.span)
		for _, resume := range []bool{false, true} {
			out := runAnchor(t, r, msgs, c.span, resume)
			var gotKept []int
			var gotGaps [][2]int
			for _, m := range out {
				if m.Type == history.TypeOmitted {
					var n int
					if _, err := fmt.Sscanf(strings.TrimPrefix(m.Text, "[……此处省略 "), "%d", &n); err != nil {
						t.Fatalf("omission line %q", m.Text)
					}
					gotGaps = append(gotGaps, [2]int{n, int(m.At.Sub(msgs[0].At) / time.Minute)})
					continue
				}
				var idx int
				fmt.Sscan(m.Position, &idx)
				gotKept = append(gotKept, idx)
			}
			slices.Sort(gotKept)
			slices.SortFunc(gotGaps, func(a, b [2]int) int { return a[1] - b[1] })
			if !slices.Equal(gotKept, kept) || !slices.Equal(gotGaps, gaps) {
				t.Fatalf("n=%d span=%d anchors=%v resume=%v:\nkept %v\nwant %v\ngaps %v\nwant %v", c.n, c.span, c.anchors, resume, gotKept, kept, gotGaps, gaps)
			}
		}
	}
}

// Windows counts windows, merged ones once: anchors whose windows overlap or touch are one window, a gap makes another
// (also across a resume from the saved state).
func TestAnchorFilterCountsMergedWindowsOnce(t *testing.T) {
	for _, c := range []struct {
		anchors []int
		windows int
	}{
		{nil, 0},
		{[]int{150}, 1},
		{[]int{100, 160}, 1}, // overlapping
		{[]int{100, 201}, 1}, // touching
		{[]int{100, 202}, 2}, // one message between
		{[]int{10, 12, 14, 200, 290}, 2},
	} {
		msgs := conversation(300, c.anchors...)
		f := newAnchorFilter(mine, 50, nil)
		for end := len(msgs); end > 0; end -= 13 {
			f.Push(msgs[max(0, end-13):end])
			st := f.State()
			f = newAnchorFilter(mine, 50, &st)
		}
		f.Flush()
		if got := f.State().Windows; got != c.windows {
			t.Fatalf("anchors %v: %d windows, want %d", c.anchors, got, c.windows)
		}
	}
}

// Keep keeps the messages it picks on their own (a mention of the owner), each splitting the gap it falls in, and a
// negative span keeps an anchor alone; worked out directly and compared over random conversations and page sizes, with
// and without a resume from the saved state after every page.
func TestAnchorFilterKeepsMentionsAlone(t *testing.T) {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	mention := func(m history.SourceMessage) bool { return m.Mentioned }
	for i := 0; i < 200; i++ {
		n, span := 1+r.Intn(300), r.Intn(20)-3 // a negative span: anchors alone
		msgs := conversation(n)
		for j := r.Intn(6); j > 0; j-- {
			msgs[r.Intn(n)].Mine = true
		}
		for j := r.Intn(6); j > 0; j-- {
			msgs[r.Intn(n)].Mentioned = true
		}
		width := max(span, 0)
		if span == 0 {
			width = AnchorSpan
		}
		keep := make([]bool, n)
		any := false
		for k, m := range msgs {
			switch {
			case m.Mine:
				for j := max(0, k-width); j <= min(n-1, k+width); j++ {
					keep[j] = true
				}
				any = true
			case m.Mentioned:
				keep[k], any = true, true
			}
		}
		var kept []int
		var gaps [][2]int
		for k := 0; any && k < n; {
			if keep[k] {
				kept = append(kept, k)
				k++
				continue
			}
			j := k
			for j < n && !keep[j] {
				j++
			}
			gaps = append(gaps, [2]int{j - k, k})
			k = j
		}
		for _, resume := range []bool{false, true} {
			f := newAnchorFilter(mine, span, nil)
			f.Keep = mention
			var out []history.SourceMessage
			for end := n; end > 0; {
				start := max(0, end-1-r.Intn(16))
				out = append(out, f.Push(msgs[start:end])...)
				end = start
				if resume {
					raw, _ := json.Marshal(f.State())
					var st history.AnchorFilterState
					if err := json.Unmarshal(raw, &st); err != nil {
						t.Fatal(err)
					}
					f = newAnchorFilter(mine, span, &st)
					f.Keep = mention
				}
			}
			out = append(out, f.Flush()...)
			var gotKept []int
			var gotGaps [][2]int
			for _, m := range out {
				if m.Type == history.TypeOmitted {
					var c int
					if _, err := fmt.Sscanf(strings.TrimPrefix(m.Text, "[……此处省略 "), "%d", &c); err != nil { // i18n-ignore: archive data
						t.Fatalf("omission line %q", m.Text)
					}
					gotGaps = append(gotGaps, [2]int{c, int(m.At.Sub(msgs[0].At) / time.Minute)})
					continue
				}
				var idx int
				fmt.Sscan(m.Position, &idx)
				gotKept = append(gotKept, idx)
			}
			slices.Sort(gotKept)
			slices.SortFunc(gotGaps, func(a, b [2]int) int { return a[1] - b[1] })
			if !slices.Equal(gotKept, kept) || !slices.Equal(gotGaps, gaps) {
				t.Fatalf("n=%d span=%d resume=%v:\nkept %v\nwant %v\ngaps %v\nwant %v", n, span, resume, gotKept, kept, gotGaps, gaps)
			}
		}
	}
}

func parseFilterOutput(t *testing.T, base time.Time, out []history.SourceMessage) (kept []int, gaps [][2]int) {
	t.Helper()
	for _, m := range out {
		if m.Type == history.TypeOmitted {
			var c int
			if _, err := fmt.Sscanf(strings.TrimPrefix(m.Text, "[……此处省略 "), "%d", &c); err != nil { // i18n-ignore: archive data
				t.Fatalf("omission line %q", m.Text)
			}
			gaps = append(gaps, [2]int{c, int(m.At.Sub(base) / time.Minute)})
			continue
		}
		var idx int
		fmt.Sscan(m.Position, &idx)
		kept = append(kept, idx)
	}
	slices.Sort(kept)
	slices.SortFunc(gaps, func(a, b [2]int) int {
		if a[1] != b[1] {
			return a[1] - b[1]
		}
		return a[0] - b[0]
	})
	return kept, gaps
}

// Asymmetric mine/mention context widths (and mentions-only plans) buffer up to the wider active span in Ring.
// When a narrower anchor arrives, excess ring entries must be dropped before counting the new window and closing
// the gap, so omission lines and Windows counts stay exact across page boundaries and restarts.
func TestAnchorFilterAsymmetricSpansGapsAndWindows(t *testing.T) {
	mention := func(m history.SourceMessage) bool { return m.Mentioned }
	reacted := func(m history.SourceMessage) bool { return len(m.Reactions) > 0 }

	t.Run("narrower_anchor_closes_ring_gap_before_window", func(t *testing.T) {
		msgs := conversation(20, 7) // mine anchor at 7 (span 2 -> [5..9])
		msgs[17].Mentioned = true   // mention anchor at 17 (span 5 -> [12..19]); gap [10..11] stays inside ringCap=5
		f := newAnchorFilter(mine, 2, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 5

		out := f.Push(msgs)
		if !slices.IsSortedFunc(out, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
			t.Fatalf("emitted page is not oldest first: %v", out)
		}
		out = append(out, f.Flush()...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := []int{5, 6, 7, 8, 9, 12, 13, 14, 15, 16, 17, 18, 19}
		wantGaps := [][2]int{{5, 0}, {2, 10}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		if got := f.State().Windows; got != 2 {
			t.Fatalf("windows=%d, want 2", got)
		}
	})

	t.Run("ring_drop_merges_with_prior_gap_and_splits_on_keep", func(t *testing.T) {
		msgs := conversation(30, 25) // mine window [20..29]
		msgs[12].Mentioned = true    // mention window [11..13]
		msgs[14].Reactions = []history.SourceReaction{{Key: "ok", Mine: true}}
		f := newAnchorFilter(mine, 5, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 1
		f.Keep = reacted

		out := f.Push(msgs)
		if !slices.IsSortedFunc(out, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
			t.Fatalf("emitted page is not oldest first: %v", out)
		}
		out = append(out, f.Flush()...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := []int{11, 12, 13, 14, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29}
		wantGaps := [][2]int{{11, 0}, {5, 15}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		if got := f.State().Windows; got != 2 {
			t.Fatalf("windows=%d, want 2", got)
		}
	})

	t.Run("keep_after_omitted_ring_entry_still_counts_separated_window", func(t *testing.T) {
		msgs := conversation(25, 19) // mine window [14..24]
		msgs[10].Mentioned = true    // mention window [9..11]; ring holds [13, 12(Keep), 11]
		msgs[12].Reactions = []history.SourceReaction{{Key: "ok", Mine: true}}
		f := newAnchorFilter(mine, 5, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 1
		f.Keep = reacted

		out := append(f.Push(msgs), f.Flush()...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := []int{9, 10, 11, 12, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24}
		wantGaps := [][2]int{{9, 0}, {1, 13}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		if got := f.State().Windows; got != 2 {
			t.Fatalf("windows=%d, want 2", got)
		}
	})

	t.Run("mentions_only_without_mine_anchor", func(t *testing.T) {
		msgs := conversation(20)
		msgs[10].Mentioned = true // window [8..12]
		f := newAnchorFilter(nil, 50, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 2

		var out []history.SourceMessage
		for end := len(msgs); end > 0; end -= 3 {
			out = append(out, f.Push(msgs[max(0, end-3):end])...)
			if got := len(f.State().Ring); got > 2 {
				t.Fatalf("mentions-only ring grew to %d, want <= 2", got)
			}
		}
		out = append(out, f.Flush()...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := []int{8, 9, 10, 11, 12}
		wantGaps := [][2]int{{8, 0}, {7, 13}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		if got := f.State().Windows; got != 1 {
			t.Fatalf("windows=%d, want 1", got)
		}
	})

	t.Run("asymmetric_matrix_with_resume", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		for i := 0; i < 150; i++ {
			n := 5 + r.Intn(180)
			useMine := r.Intn(4) != 0
			useKeep := r.Intn(2) == 0
			mineSpan := r.Intn(16) - 2 // includes negative (anchor alone) and 0 (AnchorSpan)
			mentionSpan := 1 + r.Intn(15)
			msgs := conversation(n)
			for j := r.Intn(5); j > 0; j-- {
				msgs[r.Intn(n)].Mine = true
			}
			for j := r.Intn(5); j > 0; j-- {
				msgs[r.Intn(n)].Mentioned = true
			}
			if useKeep {
				for j := r.Intn(6); j > 0; j-- {
					msgs[r.Intn(n)].Reactions = []history.SourceReaction{{Key: "ok", Mine: true}}
				}
			}

			var firstKept []int
			var firstGaps [][2]int
			var firstWindows int
			for _, resume := range []bool{false, true} {
				var anchorPred func(history.SourceMessage) bool
				if useMine {
					anchorPred = mine
				}
				build := func(st *history.AnchorFilterState) *anchorFilter {
					f := newAnchorFilter(anchorPred, mineSpan, st)
					f.MentionAnchor = mention
					f.MentionSpan = mentionSpan
					if useKeep {
						f.Keep = reacted
					}
					return f
				}
				f := build(nil)
				var out []history.SourceMessage
				for end := n; end > 0; {
					start := max(0, end-1-r.Intn(16))
					emitted := f.Push(msgs[start:end])
					if !slices.IsSortedFunc(emitted, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
						t.Fatalf("case %d resume=%v: page output not oldest first: %v", i, resume, emitted)
					}
					out = append(out, emitted...)
					end = start
					if resume {
						raw, err := json.Marshal(f.State())
						if err != nil {
							t.Fatal(err)
						}
						var st history.AnchorFilterState
						if err := json.Unmarshal(raw, &st); err != nil {
							t.Fatal(err)
						}
						f = build(&st)
					}
				}
				out = append(out, f.Flush()...)
				gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
				// Every emitted non-omission message must be unique, and gotGaps must be the exact
				// maximal contiguous omitted intervals partitioning [0..n-1] \ gotKept.
				keepSet := make([]bool, n)
				for _, idx := range gotKept {
					if idx < 0 || idx >= n || keepSet[idx] {
						t.Fatalf("case %d resume=%v: invalid or duplicate kept index %d in %v", i, resume, idx, gotKept)
					}
					keepSet[idx] = true
				}
				var wantGaps [][2]int
				for k := 0; len(gotKept) > 0 && k < n; {
					if keepSet[k] {
						k++
						continue
					}
					j := k
					for j < n && !keepSet[j] {
						j++
					}
					wantGaps = append(wantGaps, [2]int{j - k, k})
					k = j
				}
				if !slices.Equal(gotGaps, wantGaps) {
					t.Fatalf("case %d n=%d useMine=%v useKeep=%v mineSpan=%d mentionSpan=%d resume=%v:\nkept=%v\ngaps=%v want=%v",
						i, n, useMine, useKeep, mineSpan, mentionSpan, resume, gotKept, gotGaps, wantGaps)
				}
				if !useKeep {
					wantWindows := 0
					for k := 0; k < n; k++ {
						if keepSet[k] && (k == 0 || !keepSet[k-1]) {
							wantWindows++
						}
					}
					if f.State().Windows != wantWindows {
						t.Fatalf("case %d n=%d useMine=%v mineSpan=%d mentionSpan=%d resume=%v: windows=%d want=%d (kept=%v)",
							i, n, useMine, mineSpan, mentionSpan, resume, f.State().Windows, wantWindows, gotKept)
					}
				}
				if !resume {
					firstKept, firstGaps, firstWindows = gotKept, gotGaps, f.State().Windows
				} else if !slices.Equal(gotKept, firstKept) || !slices.Equal(gotGaps, firstGaps) || f.State().Windows != firstWindows {
					t.Fatalf("case %d resume diverged: kept=%v/%v gaps=%v/%v windows=%d/%d",
						i, gotKept, firstKept, gotGaps, firstGaps, f.State().Windows, firstWindows)
				}
			}
		}
	})
}
