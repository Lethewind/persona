package docwriter_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// TestLegacyFormatTolerance proves the writer reads minimal/old-shape parts
// (missing newer fields, segments without speaker/N) and still performs a
// segment relabel and rename without dropping the record.
func TestLegacyFormatTolerance(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	svc := newTestService(t, st)
	id := testDomain

	// A hand-written old meta.json with only the fields older clients wrote.
	oldMeta := []byte(`{
  "id": "` + id + `",
  "revision": 1,
  "kind": "meeting",
  "started_at": "2026-12-01T10:00:00Z",
  "title": "旧格式会议",
  "device": "phone",
  "segments": 2,
  "relevance": 0
}
`)
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: 0,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: oldMeta},
			{Kind: kbdoc.DocSegments, Content: []byte(`[{"start":0,"end":1,"text":"旧的第一段"},{"start":2,"end":3,"text":"旧的第二段"}]`)},
			{Kind: kbdoc.DocTranscript, Content: []byte("# 旧\n")},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Segment-only speaker edit works with no meeting roster part present.
	out, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:       docwriter.RecordID(id),
		Segments: []docwriter.SegmentSpeakerEdit{{Index: 0, Speaker: "s1"}},
	})
	if err != nil {
		t.Fatalf("speakers on legacy record: %v", err)
	}
	if !out.Changed || out.Relabeled != 1 {
		t.Fatalf("out = %+v", out)
	}
	segs := segmentsOf(t, st, id)
	if segs[0].Speaker != "s1" || segs[1].Speaker != "" {
		t.Fatalf("legacy relabel mismatch: %+v %+v", segs[0], segs[1])
	}

	// Rename reads the old meta and preserves the carried title until changed.
	r, err := svc.Rename(ctx, docwriter.RenameRequest{ID: docwriter.RecordID(id), Title: "新名字"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Changed {
		t.Fatal("rename should change")
	}
	m := metaOf(t, st, id)
	if m.Title != "旧格式会议" || m.Renamed != "新名字" {
		t.Fatalf("carried title=%q renamed=%q", m.Title, m.Renamed)
	}
	if m.Kind != docwriter.KindMeeting {
		t.Fatalf("kind lost: %q", m.Kind)
	}
}

// TestTranscriptEchoAndBookmarkGolden covers Persona echo marking and bookmark
// lines in the re-rendered transcript.
func TestTranscriptEchoAndBookmarkGolden(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)

	u := meetingUpload()
	u.Segments = []materialalgo.Segment{
		{Start: 0, End: 1, Text: "我先说一句"},
		{Start: 5, End: 6, Text: "Persona 的回声", Echo: true},
	}
	u.Bookmarks = []materialalgo.TranscriptBookmark{{At: 12, Label: "重点：结论"}}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: testDomain, Upload: u,
	}); err != nil {
		t.Fatal(err)
	}
	got := string(st.transcriptBytes(did(testDomain)))
	want := "# 录音 · 产品周会 · 2026-12-01 10:00 · UTC\n\n" +
		"- 10:00:00 我先说一句\n" +
		"- 10:00:05 [Persona 回声] Persona 的回声\n" +
		"- 10:00:12 [书签] 重点：结论\n"
	if got != want {
		t.Fatalf("echo/bookmark golden mismatch\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

// TestMetaJSONUnknownTolerated ensures decoding a meta with fields the strong
// type does not model does not error (forward/historical tolerance).
func TestMetaUnknownFieldsTolerated(t *testing.T) {
	var m docwriter.Meta
	raw := []byte(`{"id":"x","kind":"meeting","future_field":{"a":1},"another":[1,2]}`)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unknown fields should be ignored: %v", err)
	}
	if m.Kind != docwriter.KindMeeting {
		t.Fatalf("kind = %q", m.Kind)
	}
}
