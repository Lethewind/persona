package docwriter_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// TestPutMeetingEquivalence asserts the writer's meta/segments/transcript for
// a canonical Chinese meeting against the legacy writers contract values.
func TestPutMeetingEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)

	out := seedMeeting(t, ctx, svc, testDomain)
	if !out.Created || !out.Changed || out.Status != docwriter.StatusStored {
		t.Fatalf("outcome = %+v, want created+changed stored", out)
	}
	if out.Revision != 1 {
		t.Fatalf("record revision = %d, want 1", out.Revision)
	}
	// The fixture carries a user title, so the title pipeline has no gap.
	if out.TitleDue {
		t.Fatalf("TitleDue must be false when a user title is present")
	}

	m := metaOf(t, st, testDomain)
	if m.ID != testDomain {
		t.Errorf("meta.id = %q", m.ID)
	}
	if m.Revision != 1 {
		t.Errorf("meta.revision (business) = %d, want upload revision 1", m.Revision)
	}
	if m.Kind != docwriter.KindMeeting {
		t.Errorf("kind = %q", m.Kind)
	}
	if m.Title != "产品周会" {
		t.Errorf("title = %q", m.Title)
	}
	if m.Name != "产品周会" {
		t.Errorf("name = %q, want title precedence", m.Name)
	}
	wantStart := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if !m.StartedAt.Equal(wantStart) {
		t.Errorf("started_at = %v, want %v", m.StartedAt, wantStart)
	}
	if m.Device != "phone" || m.Language != "zh-CN" {
		t.Errorf("device=%q language=%q", m.Device, m.Language)
	}
	if m.Segments != 2 {
		t.Errorf("segments count = %d, want 2", m.Segments)
	}
	// Chars count excludes echo and counts runes: 6 + 8 = 14.
	if m.Chars != 14 {
		t.Errorf("chars = %d, want 14", m.Chars)
	}
	if !m.Updated.Equal(fixedClock) {
		t.Errorf("updated = %v, want fixed clock %v", m.Updated, fixedClock)
	}

	segs := segmentsOf(t, st, testDomain)
	if len(segs) != 2 {
		t.Fatalf("segments len = %d, want 2", len(segs))
	}
	if segs[0].Text != "你好，世界。" || segs[0].Start != 0 {
		t.Errorf("seg0 = %+v", segs[0])
	}
	if segs[1].Text != "第二句：测试标点" {
		t.Errorf("seg1 text = %q", segs[1].Text)
	}
	// A meeting upload never carries day N / source / speaker through CleanUpload.
	for i, sg := range segs {
		if sg.N != 0 || sg.Source != "" || sg.Speaker != "" {
			t.Errorf("meeting seg %d leaked day/hub fields: %+v", i, sg)
		}
	}

	wantTranscript := "# 录音 · 产品周会 · 2026-12-01 10:00 · UTC\n\n" +
		"- 10:00:00 你好，世界。\n" +
		"- 10:00:10 第二句：测试标点\n"
	if got := string(st.transcriptBytes(did(testDomain))); got != wantTranscript {
		t.Fatalf("transcript golden mismatch\n--- got ---\n%q\n--- want ---\n%q", got, wantTranscript)
	}

	// The commit carried the core triple and base 0 (create-only).
	if st.commitCalls != 1 {
		t.Fatalf("commitCalls = %d, want 1", st.commitCalls)
	}
}

// TestPutMeetingStaleRevision verifies the legacy stale guard: a newer stored
// business revision rejects an older upload as StatusStale without a write.
func TestPutMeetingStaleRevision(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	older := meetingUpload()
	// Advance the stored business revision with a newer upload.
	newer := meetingUpload()
	newer.Revision = 5
	newer.Title = "新标题"
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: newer}); err != nil {
		t.Fatal(err)
	}
	callsBefore := st.commitCalls

	older.Revision = 4
	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: older})
	if err != nil {
		t.Fatalf("stale upload should be a result, not error: %v", err)
	}
	if out.Status != docwriter.StatusStale || out.Changed {
		t.Fatalf("out = %+v, want stale unchanged", out)
	}
	if st.commitCalls != callsBefore {
		t.Fatalf("stale upload must not commit: calls %d -> %d", callsBefore, st.commitCalls)
	}
	m := metaOf(t, st, testDomain)
	if m.Revision != 5 || m.Title != "新标题" {
		t.Fatalf("stored meta changed: rev=%d title=%q", m.Revision, m.Title)
	}
}

// TestPutRecordingInvalidInput checks explicit rejection of malformed uploads
// and ids without touching the store.
func TestPutRecordingInvalidInput(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)

	bad := meetingUpload()
	bad.Device = "fridge"
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: bad}); err == nil {
		t.Fatal("want invalid device error")
	}
	badID := meetingUpload()
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: "bad id!", Upload: badID}); err == nil {
		t.Fatal("want invalid domain id error")
	}
	if st.revision(did(testDomain)) != 0 {
		t.Fatal("invalid input must not create a domain")
	}
}

// TestDayNamingPrecedence covers the legacy recordingName branches.
func TestDayNamingPrecedence(t *testing.T) {
	ctx := context.Background()
	loc := shanghai(t)

	cases := []struct {
		name string
		mut  func(u *materialalgo.Upload)
		want string
	}{
		{
			name: "day date label with no title",
			mut: func(u *materialalgo.Upload) {
				u.Kind = materialalgo.KindDay
				u.Title = ""
				u.Day = "2026-11-11"
				u.TZ = "Asia/Shanghai"
				u.StartedAt = time.Date(2026, 11, 11, 0, 0, 0, 0, loc)
			},
			want: "全天录音 2026-11-11",
		},
		{
			name: "renamed wins",
			mut: func(u *materialalgo.Upload) {
				u.Kind = materialalgo.KindMeeting
				u.Title = "上传标题"
			},
			want: "上传标题",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, svc := newMemService(t, docwriter.WithZone(loc))
			u := meetingUpload()
			tc.mut(&u)
			id := map[string]string{
				"day date label with no title": "00000000-0000-4000-8000-000000000002",
				"renamed wins":                 "00000000-0000-4000-8000-000000000003",
			}[tc.name]
			if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(id), Upload: u}); err != nil {
				t.Fatal(err)
			}
			m := metaOf(t, st, id)
			if m.Name != tc.want {
				t.Fatalf("name = %q, want %q", m.Name, tc.want)
			}
		})
	}
}
