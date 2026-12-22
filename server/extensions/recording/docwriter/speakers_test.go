package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// seedMeetingRoster commits a historical meeting.json with a two-person roster
// and one preserved extra top-level field, mirroring the legacy shape.
func seedMeetingRoster(t *testing.T, st *memKBStore, id string, baseRev int64, meeting map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(meeting, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if _, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: baseRev,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: raw, Revision: 0}},
	}); err != nil {
		t.Fatalf("seed meeting: %v", err)
	}
}

func legacyMeetingFixture() map[string]any {
	return map[string]any{
		"room": map[string]any{"id": "room-1", "name": "七号会议室"},
		"speakers": map[string]any{
			"state": "ready",
			"next":  3,
			"people": []any{
				map[string]any{"id": "s1", "name": "旧名一", "me": true},
				map[string]any{"id": "s2", "name": "旧名二"},
			},
			"stats": map[string]any{
				"s1": map[string]any{"seconds": 12.5, "lines": 3},
			},
			"edits": map[string]any{"name": 0},
		},
		"revs": map[string]any{"speakers": 1},
	}
}

func TestSpeakersRenameAndRelabelEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	seedMeetingRoster(t, st, testDomain, 1, legacyMeetingFixture())

	out, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID: testDomain,
		Names: []docwriter.SpeakerRename{
			{ID: "s1", Name: "张伟"},
			{ID: "s2", Name: "李娜"},
		},
		Segments: []docwriter.SegmentSpeakerEdit{
			{Index: 0, Speaker: "s1", Unsure: true},
			{Index: 1, Speaker: "s2", Unsure: false},
		},
	})
	if err != nil {
		t.Fatalf("Speakers: %v", err)
	}
	if !out.Changed || out.RenamedNames != 2 || out.Relabeled != 2 {
		t.Fatalf("out = %+v, want changed renamed2 relabeled2", out)
	}
	// Segments changed -> core record revision advances.
	if out.Revision != 2 {
		t.Fatalf("revision = %d, want 2", out.Revision)
	}

	segs := segmentsOf(t, st, testDomain)
	if segs[0].Speaker != "s1" || !segs[0].SpeakerUnsure {
		t.Errorf("seg0 = %+v, want s1 unsure", segs[0])
	}
	if segs[1].Speaker != "s2" || segs[1].SpeakerUnsure {
		t.Errorf("seg1 = %+v, want s2 sure", segs[1])
	}

	meeting := st.meetingBytes(did(testDomain))
	var got map[string]any
	if err := json.Unmarshal(meeting, &got); err != nil {
		t.Fatal(err)
	}
	speakers := got["speakers"].(map[string]any)
	people := speakers["people"].([]any)
	p1 := people[0].(map[string]any)
	p2 := people[1].(map[string]any)
	if p1["name"] != "张伟" || p2["name"] != "李娜" {
		t.Errorf("names not updated: %v / %v", p1["name"], p2["name"])
	}
	// Unrelated roster fields survive.
	if p1["me"] != true {
		t.Errorf("me flag lost: %v", p1)
	}
	if speakers["state"] != "ready" {
		t.Errorf("state lost: %v", speakers["state"])
	}
	stats := speakers["stats"].(map[string]any)
	if stats["s1"] == nil {
		t.Error("stats lost")
	}
	edits := speakers["edits"].(map[string]any)
	if edits["name"].(float64) != 2 {
		t.Errorf("edits.name = %v, want 2", edits["name"])
	}
	// Unrelated top-level meeting field survives the whole-document rewrite.
	if room, ok := got["room"].(map[string]any); !ok || room["name"] != "七号会议室" {
		t.Errorf("room field not preserved: %v", got["room"])
	}
	// Core-carried token advances the speakers vector exactly once per change.
	revs := got["revs"].(map[string]any)
	if revs["speakers"].(float64) != 2 {
		t.Errorf("revs.speakers = %v, want 2 (carried 1 + bump)", revs["speakers"])
	}
}

func TestSpeakersNameOnlyDoesNotAdvanceRecordRevision(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	seedMeetingRoster(t, st, testDomain, 1, legacyMeetingFixture())

	out, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:    testDomain,
		Names: []docwriter.SpeakerRename{{ID: "s1", Name: "王芳"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Changed || out.RenamedNames != 1 || out.Relabeled != 0 {
		t.Fatalf("out = %+v", out)
	}
	// A meeting-only commit keeps the record revision at 1.
	if st.revision(did(testDomain)) != 1 {
		t.Errorf("record revision = %d, want 1 for meeting-only write", st.revision(did(testDomain)))
	}
}

func TestSpeakersNoopRelabel(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	// Pre-label segment 0 as s1/unsure.
	raw := st.segmentsBytes(did(testDomain))
	var segs []docwriter.Segment
	if err := json.Unmarshal(raw, &segs); err != nil {
		t.Fatal(err)
	}
	segs[0].Speaker = "s1"
	segs[0].SpeakerUnsure = true
	newRaw, _ := json.MarshalIndent(segs, "", "  ")
	newRaw = append(newRaw, '\n')
	commitMetaRawSegments(t, st, testDomain, 1, newRaw)

	calls := st.commitCalls
	out, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:       testDomain,
		Segments: []docwriter.SegmentSpeakerEdit{{Index: 0, Speaker: "s1", Unsure: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed || out.Relabeled != 0 {
		t.Fatalf("out = %+v, want noop", out)
	}
	if st.commitCalls != calls {
		t.Fatalf("noop speakers committed: %d -> %d", calls, st.commitCalls)
	}
}

func TestSpeakersValidation(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	cases := []struct {
		name string
		req  docwriter.SpeakersRequest
	}{
		{"empty", docwriter.SpeakersRequest{ID: testDomain}},
		{"bad id", docwriter.SpeakersRequest{ID: testDomain, Names: []docwriter.SpeakerRename{{ID: "speaker-1", Name: "x"}}}},
		{"leading zero", docwriter.SpeakersRequest{ID: testDomain, Names: []docwriter.SpeakerRename{{ID: "s01", Name: "x"}}}},
		{"empty name", docwriter.SpeakersRequest{ID: testDomain, Names: []docwriter.SpeakerRename{{ID: "s1", Name: "   "}}}},
		{"multiline name", docwriter.SpeakersRequest{ID: testDomain, Names: []docwriter.SpeakerRename{{ID: "s1", Name: "a\nb"}}}},
		{"bad segment speaker", docwriter.SpeakersRequest{ID: testDomain, Segments: []docwriter.SegmentSpeakerEdit{{Index: 0, Speaker: "x1"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Speakers(ctx, tc.req); !errors.Is(err, docwriter.ErrInvalidRequest) {
				t.Fatalf("want ErrInvalidRequest, got %v", err)
			}
		})
	}

	// Index out of range is a validation error after the read.
	_, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:       testDomain,
		Segments: []docwriter.SegmentSpeakerEdit{{Index: 99, Speaker: "s1"}},
	})
	if !errors.Is(err, docwriter.ErrInvalidRequest) {
		t.Fatalf("out-of-range want ErrInvalidRequest, got %v", err)
	}

	// Renaming a speaker absent from the roster is NotFound.
	_, err = svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:    testDomain,
		Names: []docwriter.SpeakerRename{{ID: "s9", Name: "鬼"}},
	})
	if !errors.Is(err, docwriter.ErrNotFound) {
		t.Fatalf("missing roster want ErrNotFound, got %v", err)
	}
}

func TestSpeakersRejectsOverflowingSpeakerID(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	calls := st.commitCalls

	// 2^64 + 1 wraps to 1 under unchecked 64-bit (and 32-bit) integer arithmetic.
	const overflowID = docwriter.SpeakerID("s18446744073709551617")

	if _, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:    testDomain,
		Names: []docwriter.SpeakerRename{{ID: overflowID, Name: "Alice"}},
	}); !errors.Is(err, docwriter.ErrInvalidRequest) {
		t.Fatalf("Names with overflowing id: want ErrInvalidRequest, got %v", err)
	}

	if _, err := svc.Speakers(ctx, docwriter.SpeakersRequest{
		ID:       testDomain,
		Segments: []docwriter.SegmentSpeakerEdit{{Index: 0, Speaker: overflowID}},
	}); !errors.Is(err, docwriter.ErrInvalidRequest) {
		t.Fatalf("Segments with overflowing id: want ErrInvalidRequest, got %v", err)
	}
	if st.commitCalls != calls {
		t.Fatalf("overflowing speaker id must not commit: calls %d -> %d", calls, st.commitCalls)
	}
}

func commitMetaRawSegments(t *testing.T, st *memKBStore, id string, baseRev int64, raw []byte) {
	t.Helper()
	if _, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: baseRev,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: raw}},
	}); err != nil {
		t.Fatalf("seed segments: %v", err)
	}
}
