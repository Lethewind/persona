package docwriter

import (
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// renderTranscriptAt renders transcript.md for a meta and its stored segments
// through the shared pure algorithm. It is the extension-side counterpart of
// kb.Store.renderTranscript: the same header, clock zone and line ordering.
func renderTranscriptAt(m *Meta, segs []Segment, zone *time.Location) string {
	in := materialalgo.TranscriptInput{
		Title:     m.Title,
		AITitle:   m.AITitle,
		StartedAt: m.StartedAt,
		Zone:      zone,
	}
	for _, sg := range segs {
		in.Segments = append(in.Segments, materialalgo.TranscriptSegment{
			Start: sg.Start, Text: sg.Text, Echo: sg.Echo,
		})
	}
	for _, b := range m.Bookmarks {
		in.Bookmarks = append(in.Bookmarks, materialalgo.TranscriptBookmark{At: b.At, Label: b.Label})
	}
	return materialalgo.RenderTranscript(in)
}

// recordChars mirrors recordingwire.RecordChars: runes of non-echo lines.
func recordChars(segs []Segment) int {
	n := 0
	for _, sg := range segs {
		if sg.Echo {
			continue
		}
		n += utf8.RuneCountInString(sg.Text)
	}
	return n
}
