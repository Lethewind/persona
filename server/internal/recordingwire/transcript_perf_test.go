package recordingwire

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// One caption is enough for the hub's words to be read, wherever it is in the upload.
func TestTranscriptOfRecordFindsTheCaptionAmongTimedSegments(t *testing.T) {
	hub := []kbwire.RecordingSegment{{Start: 2, End: 6, Text: "Please walk through the launch schedule today."}, {Start: 10, End: 12, Text: "Okay."}}
	timed := kbwire.RecordingSegment{Start: 20, End: 24, Text: hub[0].Text}
	caption := kbwire.RecordingSegment{Start: 40, End: 40, Text: hub[0].Text}
	inverted := kbwire.RecordingSegment{Start: 40, End: 39, Text: hub[0].Text}
	for _, device := range [][]kbwire.RecordingSegment{{timed}, {timed, caption}, {caption, timed}, {timed, inverted}} {
		got := TranscriptOfRecord(true, device, hub)
		if len(got) != 3 || got[0].Source != SourceHub || got[1].Source != SourceHub || got[2].Start != timed.Start || got[2].Source != SourceDevice {
			t.Errorf("device %v: got %v, want the hub's lines and the timed segment", device, got)
		}
	}
}

func BenchmarkTranscriptOfRecord(b *testing.B) {
	for _, lines := range []int{150, 1000, 3000} {
		var hub, timed, captions []kbwire.RecordingSegment
		for i := range lines {
			at, text := float64(i)*3.6, fmt.Sprintf("今天我们先过一下第%d项，确认下周的安排和人员。", i)
			hub = append(hub, kbwire.RecordingSegment{Start: at, End: at + 2.5, Text: text})
			timed = append(timed, kbwire.RecordingSegment{Start: at + 0.1, End: at + 2.6, Text: text})
			captions = append(captions, kbwire.RecordingSegment{Start: at + 30, End: at + 30, Text: text})
		}
		for _, c := range []struct {
			name   string
			device []kbwire.RecordingSegment
		}{{"timed", timed}, {"captions", captions}} {
			b.Run(fmt.Sprintf("%s/%d", c.name, lines), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					TranscriptOfRecord(true, c.device, hub)
				}
			})
		}
	}
}
