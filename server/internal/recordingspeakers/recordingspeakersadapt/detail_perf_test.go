package recordingspeakersadapt

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingspeakers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// On a half-second grid, a line overlaps a speaker for as many half seconds as the speaker's turns cover of it.
func TestOverlapLineCountsEveryTurnItReaches(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	span := func(longest int) (from, to int, _ recordingspeakers.Span) {
		from = r.IntN(80)
		to = from + 1 + r.IntN(longest)
		start, end := domaintest.Ok(t, recordingspeakers.ParseSeconds(float64(from)/2)), domaintest.Ok(t, recordingspeakers.ParseSeconds(float64(to)/2))
		return from, to, domaintest.Ok(t, recordingspeakers.NewSpan(start, end))
	}
	for range 2000 {
		var turns []recordingspeakers.Turn
		spoken := map[string]map[int]bool{}
		for range r.IntN(30) {
			from, to, sp := span(6)
			id := fmt.Sprintf("s%d", 1+r.IntN(3))
			turns = append(turns, domaintest.Ok(t, recordingspeakers.NewTurn(sp, domaintest.Ok(t, recordingspeakers.ParseSpeakerID(id)))))
			for at := from; at < to; at++ {
				if spoken[id] == nil {
					spoken[id] = map[int]bool{}
				}
				spoken[id][at] = true
			}
		}
		from, to, line := span(20)
		want := map[string]float64{}
		for id, half := range spoken {
			for at := from; at < to; at++ {
				if half[at] {
					want[id] += 0.5
				}
			}
		}
		got := overlapsReader{out: map[string]float64{}}
		recordingspeakers.OverlapLine(recordingspeakers.NewTurns(turns), line).Accept(&got)
		if !maps.Equal(got.out, want) {
			t.Fatalf("line %v over %v: got %v, want %v", line, turns, got.out, want)
		}
	}
}

// BenchmarkProjectDetail labels a meeting's lines from its speaker timeline, as each read of the recording does.
func BenchmarkProjectDetail(b *testing.B) {
	for _, c := range []struct{ lines, turns, speakers int }{{150, 120, 3}, {1000, 1000, 6}, {3000, 4000, 8}} {
		b.Run(fmt.Sprintf("lines=%d/turns=%d/speakers=%d", c.lines, c.turns, c.speakers), func(b *testing.B) {
			end := float64(c.lines) * 3.6
			in := recordingwire.SpeakerDetailInput{Rev: 1, EndSeconds: end, Timing: recordingwire.TimingExact,
				Speakers: recordingwire.MeetingSpeakers{State: recordingwire.SpeakerStateReady, Quality: recordingwire.SpeakerQualityOk, Next: c.speakers + 1, Stats: map[recordingwire.SpeakerID]recordingwire.SpeakerStat{}},
				Turns:    &recordingwire.SpeakerTurnsFile{Source: recordingwire.SpeakerSourceHub, Covered: []recordingwire.SpeakerSpan{{0, end}}}}
			for i := range c.speakers {
				id := recordingwire.SpeakerID(fmt.Sprintf("s%d", i+1))
				in.Speakers.People = append(in.Speakers.People, recordingwire.SpeakerPerson{ID: id})
				in.Speakers.Stats[id] = recordingwire.SpeakerStat{Seconds: 300, Lines: c.lines / c.speakers}
			}
			for i := range c.lines {
				at := float64(i) * 3.6
				in.Segments = append(in.Segments, kbwire.RecordingSegment{Start: at, End: at + 2.5, Text: "Let us check the launch schedule.", Source: recordingwire.SourceHub})
			}
			step := end / float64(c.turns)
			for i := range c.turns {
				at := float64(i) * step
				in.Turns.Turns = append(in.Turns.Turns, recordingwire.SpeakerTurn{Start: at, End: at + step*0.9, Speaker: in.Speakers.People[i*7%c.speakers].ID})
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := ProjectDetail(in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
