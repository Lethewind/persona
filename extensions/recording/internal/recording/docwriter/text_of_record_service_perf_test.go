package docwriter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// benchHubMeeting is a meeting transcribed on the hub with lines sentences there and the same ones from the phone, each
// 4 s long and followed by 0.5 s of silence. upload is the phone's.
func benchHubMeeting(b *testing.B, lines int) (svc *docwriter.Service, upload materialalgo.Upload) {
	b.Helper()
	ctx, st := context.Background(), NewMemStore()
	svc = docwriter.New(st)
	texts := []string{
		"The rollout plan looks fine, but we still need a rollback owner.",
		"这个接口的 latency 从 120ms 降到了 80ms，但是 P99 还不稳定。",
		"好的，那我来跟进一下。",
	}
	upload = meetingUpload()
	upload.Segments = nil
	for i := range lines {
		at := float64(i) * 4.5
		upload.Segments = append(upload.Segments, materialalgo.Segment{Start: at, End: at + 4, Text: fmt.Sprintf("%s %d", texts[i%len(texts)], i)})
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: upload}); err != nil {
		b.Fatal(err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{DomainID: did(testDomain), BaseRevision: 1,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: []byte(`{"transcription":{"mode":"hub","state":"live"}}`)}}}); err != nil {
		b.Fatal(err)
	}
	hub, err := json.Marshal(map[string]any{"rev": 1, "pass": "live", "timing": "exact", "segments": upload.Segments})
	if err != nil {
		b.Fatal(err)
	}
	if _, _, err := st.AuxWrite(ctx, testDomain, "hub_segments.json", hub, "", true); err != nil {
		b.Fatal(err)
	}
	return svc, upload
}

func BenchmarkSpeakerDetail(b *testing.B) {
	for _, c := range []struct{ lines, speakers int }{{3, 2}, {600, 4}, {2400, 6}} {
		b.Run(fmt.Sprintf("lines=%d", c.lines), func(b *testing.B) {
			ctx := context.Background()
			svc, upload := benchHubMeeting(b, c.lines)
			req := docwriter.SpeakerTurnsImportRequest{Run: "r", Engine: "e", Source: "hub", Covered: [][2]float64{{0, float64(c.lines) * 4.5}}}
			for i, sg := range upload.Segments {
				req.Turns = append(req.Turns, docwriter.RawSpeakerTurn{Start: sg.Start, End: sg.End, Cluster: fmt.Sprint((i*7 + i/5) % c.speakers)})
			}
			if _, err := svc.ImportSpeakerTurns(ctx, testDomain, req); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if d, err := svc.SpeakerDetail(ctx, testDomain); err != nil || len(d.Spans) != c.lines {
					b.Fatal(d, err)
				}
			}
		})
	}
}

// A caption is in the silence after a sentence, where only its words can tell that it repeats the hub. Every second one
// does.
func BenchmarkPutHubMeeting(b *testing.B) {
	for _, lines := range []int{3, 600, 2400} {
		for _, c := range []struct {
			name     string
			captions int
		}{{"none", 0}, {"one", 1}, {"all", lines}} {
			b.Run(fmt.Sprintf("lines=%d/captions=%s", lines, c.name), func(b *testing.B) {
				ctx := context.Background()
				svc, upload := benchHubMeeting(b, lines)
				for i := range c.captions {
					sg := &upload.Segments[i]
					sg.Start += 4.25
					sg.End = sg.Start
					if i%2 == 1 {
						sg.Text = fmt.Sprintf("Nobody on the hub has said caption %d yet", i)
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					upload.Revision++
					if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: upload}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
