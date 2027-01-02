package docwriter

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

// fullScanOverlapLine is spOverlapLine reading every span from the first one.
func fullScanOverlapLine(ids []SpeakerID, spans map[SpeakerID][]spSpan, seg spSegment) []spHeard {
	if seg.End <= seg.Start || len(ids) == 0 {
		return nil
	}
	line := []spSpan{{seg.Start, seg.End}}
	var out []spHeard
	for _, id := range ids {
		if ov := spSpansOverlap(line, spans[id]); ov > 0 {
			out = append(out, spHeard{id, ov})
		}
	}
	return out
}

// fullScanLineInHole is lineInSpHole reading every span from the first one.
func fullScanLineInHole(span spSpan, mergedCovered []spSpan) bool {
	if len(mergedCovered) == 0 {
		return true
	}
	dur := span.end - span.start
	if dur <= 0 {
		return !pointInSpSpans(span.start, mergedCovered)
	}
	return spSpansOverlap([]spSpan{span}, mergedCovered)+floatEps < dur*coveredMinLineShare
}

// alwaysSplitTextOfRecord is transcriptOfRecord splitting every hub sentence into words.
func alwaysSplitTextOfRecord(hubMode bool, device, hub []Segment) []Segment {
	if !hubMode {
		return slices.Clone(device)
	}
	out := make([]Segment, 0, len(hub)+len(device))
	spans := make([][2]float64, 0, len(hub))
	hubNorms := make([]normHubSegment, 0, len(hub))
	for _, sg := range hub {
		sg.Source = "hub"
		out = append(out, sg)
		spans = append(spans, [2]float64{sg.Start, sg.End})
		if tokens, runeCount := transcriptNormTokens(sg.Text); runeCount > 0 {
			hubNorms = append(hubNorms, normHubSegment{start: sg.Start, end: sg.End, tokens: tokens})
		}
	}
	slices.SortStableFunc(hubNorms, func(a, b normHubSegment) int { return cmp.Compare(a.start, b.start) })
	prefixMaxEnd := make([]float64, len(hubNorms))
	maxEnd := 0.0
	for i, h := range hubNorms {
		if i == 0 || h.end > maxEnd {
			maxEnd = h.end
		}
		prefixMaxEnd[i] = maxEnd
	}
	union := unionFloatSpans(spans)
	for _, sg := range device {
		if coveredByFloatUnion(sg.Start, sg.End, union) > 0.5 {
			continue
		}
		if deviceSegmentDuplicatesHub(sg, hubNorms, prefixMaxEnd) {
			continue
		}
		sg.Source = "device"
		out = append(out, sg)
	}
	slices.SortStableFunc(out, func(a, b Segment) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

func sameOverlap(t *testing.T, spans map[SpeakerID][]spSpan, covered []spSpan, line spSpan) {
	t.Helper()
	ids, seg := []SpeakerID{"s1", "s2"}, spSegment{Start: line.start, End: line.end}
	if got, want := spOverlapLine(ids, spans, seg), fullScanOverlapLine(ids, spans, seg); !reflect.DeepEqual(got, want) {
		t.Fatalf("line %v over %v: heard %v, want %v", line, spans, got, want)
	}
	if got, want := lineInSpHole(line, covered), fullScanLineInHole(line, covered); got != want {
		t.Fatalf("line %v over %v: in a hole %v, want %v", line, covered, got, want)
	}
}

// perfTime is a time below most that often equals another one; the tenths have no exact binary form.
func perfTime(r *rand.Rand, most int) float64 {
	if r.IntN(2) == 0 {
		return float64(r.IntN(most))
	}
	return float64(r.IntN(most*10)) / 10
}

func TestLineOverlapIsThatOfAFullScan(t *testing.T) {
	spans := []spSpan{{10, 20}, {30, 40}, {50.1, 60.3}}
	for _, line := range []spSpan{
		{5, 10}, {20, 25}, {20, 30}, // touching a span's start, its end, both
		{5, 11}, {19, 25}, {10, 20}, {12, 15}, // over a start, over an end, a whole span, inside one
		{15, 55}, {0, 100}, {18, 31}, // across several
		{0, 5}, {70, 80}, {22, 28}, // before the first, after the last, between two
		{15, 15}, {10, 10}, {20, 20}, {25, 25}, {80, 80}, // no length
		{35, 15}, {80, 5}, // reversed
	} {
		sameOverlap(t, map[SpeakerID][]spSpan{"s1": spans}, spans, line)
		sameOverlap(t, nil, nil, line)
	}

	r := rand.New(rand.NewPCG(1, 2))
	randomSpans := func() []spSpan {
		raw := make([]spSpan, r.IntN(30))
		for i := range raw {
			at := perfTime(r, 60)
			raw[i] = spSpan{at, at + perfTime(r, 4)}
		}
		return mergeSpSpans(raw)
	}
	for range 5000 {
		bySpeaker, covered := map[SpeakerID][]spSpan{"s1": randomSpans(), "s2": randomSpans()}, randomSpans()
		for range 10 {
			at := perfTime(r, 62)
			sameOverlap(t, bySpeaker, covered, spSpan{at, at - 1 + perfTime(r, 12)})
		}
	}
}

func TestTextOfRecordIsThatOfSplitHubText(t *testing.T) {
	hub := []Segment{
		{Start: 0, End: 4, Text: "Hello there, everyone!"}, {Start: 5, End: 9, Text: "今天讨论进度"},
		{Start: 10, End: 14, Text: "。。。"}, {Start: 20, End: 24, Text: "..."},
	}
	for _, c := range []struct {
		name        string
		hub, device []Segment
		want        int
	}{
		{"no device lines", hub, nil, 4},
		{"timed lines, one under the hub's and one repeating it later", hub,
			[]Segment{{Start: 1, End: 3, Text: "hello"}, {Start: 30, End: 33, Text: "hello there everyone"}}, 5},
		{"captions, one under the hub's, one repeating it and one not", hub,
			[]Segment{{Start: 2, End: 2, Text: "hi"}, {Start: 30, End: 30, Text: "hello there everyone"}, {Start: 31, End: 31, Text: "a wholly different sentence"}}, 5},
		{"a repeating caption among timed lines", hub,
			[]Segment{{Start: 30, End: 33, Text: "hello there everyone"}, {Start: 34, End: 34, Text: "今天讨论进度"}, {Start: 40, End: 44, Text: "今天讨论进度"}}, 6},
		{"a repeating line that ends before it starts", hub, []Segment{{Start: 30, End: 29, Text: "今天讨论进度"}}, 4},
		{"a caption of punctuation", hub, []Segment{{Start: 30, End: 30, Text: "。。。"}}, 5},
		{"a caption over a hub of punctuation", hub[2:], []Segment{{Start: 30, End: 30, Text: "hello there everyone"}}, 3},
	} {
		got := transcriptOfRecord(true, c.device, c.hub)
		if want := alwaysSplitTextOfRecord(true, c.device, c.hub); len(got) != c.want || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %d lines %+v, want %d lines %+v", c.name, len(got), got, c.want, want)
		}
		if got := transcriptOfRecord(false, c.device, c.hub); !reflect.DeepEqual(got, c.device) {
			t.Errorf("%s, device only: %+v, want %+v", c.name, got, c.device)
		}
	}

	r := rand.New(rand.NewPCG(3, 4))
	texts := []string{"。。", "ok", "好", "Don't stop now", "ＡＢＣ 全角", "我们 下周 发布 the release", "发布 the release", "我们 下周", "今天讨论进度 please review"}
	// randomLines has up to 11 lines, one in captions of them of no length or reversed.
	randomLines := func(captions int) []Segment {
		out := make([]Segment, r.IntN(12))
		for i := range out {
			at := perfTime(r, 120)
			out[i] = Segment{Start: at, End: at + 0.1 + perfTime(r, 6), Text: texts[r.IntN(len(texts))], N: i}
			if r.IntN(captions) == 0 {
				out[i].End = at - float64(r.IntN(2))
			}
		}
		return out
	}
	for range 5000 {
		hub, device := randomLines(10), randomLines([]int{1, 6, 1000}[r.IntN(3)])
		if got, want := transcriptOfRecord(true, device, hub), alwaysSplitTextOfRecord(true, device, hub); !reflect.DeepEqual(got, want) {
			t.Fatalf("device %+v, hub %+v:\n got %+v\nwant %+v", device, hub, got, want)
		}
	}
}

// Every span of the first 400 is put on the line itself, out of order, so reading it shows in the result.
func TestLineOverlapSkipsTheSpansBeforeTheLine(t *testing.T) {
	spansReadingAs := func(line spSpan) []spSpan {
		spans := make([]spSpan, 1000)
		for i := range spans {
			spans[i] = spSpan{float64(2 * i), float64(2*i + 1)}
			if i < 400 {
				spans[i] = line
			}
		}
		return spans
	}
	heard := spOverlapLine([]SpeakerID{"s1"}, map[SpeakerID][]spSpan{"s1": spansReadingAs(spSpan{1900, 1901})}, spSegment{Start: 1900, End: 1901})
	if read := heard[0].Seconds - 1; read != 0 {
		t.Errorf("read %v of the 400 spans long before the line", read)
	}
	if gap := (spSpan{1901, 1902}); !lineInSpHole(gap, spansReadingAs(gap)) {
		t.Error("the check for a hole read the covered spans long before the line")
	}
}

func TestTimedLinesDoNotSplitTheHubText(t *testing.T) {
	const lines = 200
	var hub, device []Segment
	for i := range lines {
		at := float64(5 * i)
		hub = append(hub, Segment{Start: at, End: at + 4, Text: "We ship on Friday if the tests are green"})
		device = append(device, Segment{Start: at + 4, End: at + 5, Text: "Fine"})
	}
	if n := testing.AllocsPerRun(20, func() { transcriptOfRecord(true, device, hub) }); n >= lines {
		t.Errorf("%v allocations for %d hub sentences, want less than one each", n, lines)
	}
}

// The first line of a long timeline is where the full scan stopped at once.
func BenchmarkLineOverlap(b *testing.B) {
	for _, n := range []int{1, 3, 1000} {
		spans := make([]spSpan, n)
		for i := range spans {
			spans[i] = spSpan{float64(5 * i), float64(5*i + 4)}
		}
		ids, bySpeaker := []SpeakerID{"s1"}, map[SpeakerID][]spSpan{"s1": spans}
		for _, at := range slices.Compact([]int{0, n / 2, n - 1}) {
			b.Run(fmt.Sprintf("spans=%d/line=%d", n, at), func(b *testing.B) {
				seg := spSegment{Start: spans[at].start, End: spans[at].end}
				b.ReportAllocs()
				for b.Loop() {
					spOverlapLine(ids, bySpeaker, seg)
				}
			})
		}
	}
}
