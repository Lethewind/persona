package docwriter_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// testDomain is a token-valid logical recording id (a UUID-shaped legacy id).
const testDomain = "00000000-0000-4000-8000-000000000001"

func did(id string) kbdoc.DomainID { return kbdoc.DomainID(id) }

// fixedClock is the deterministic instant every writer timestamp derives from.
var fixedClock = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func shanghai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load Asia/Shanghai: %v", err)
	}
	return loc
}

func newTestService(t *testing.T, store kbport.Store, opts ...docwriter.Option) *docwriter.Service {
	t.Helper()
	all := []docwriter.Option{docwriter.WithClock(func() time.Time { return fixedClock })}
	all = append(all, opts...)
	return docwriter.New(store, all...)
}

func newMemService(t *testing.T, opts ...docwriter.Option) (*memKBStore, *docwriter.Service) {
	t.Helper()
	st := NewMemStore()
	return st, newTestService(t, st, opts...)
}

// meetingUpload is the canonical two-line Chinese meeting fixture used across
// the equivalence suite.
func meetingUpload() materialalgo.Upload {
	return materialalgo.Upload{
		Revision:  1,
		StartedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Device:    "phone",
		Kind:      materialalgo.KindMeeting,
		Title:     "产品周会",
		Language:  "zh-CN",
		Segments: []materialalgo.Segment{
			{Start: 0, End: 2.5, Text: "你好，世界。"},
			{Start: 10.5, End: 12, Text: "第二句：测试标点"},
		},
	}
}

// seedMeeting writes the canonical meeting through PutRecording and fails the
// test on error.
func seedMeeting(t *testing.T, ctx context.Context, svc *docwriter.Service, id string) *docwriter.WriteOutcome {
	t.Helper()
	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(id), Upload: meetingUpload()})
	if err != nil {
		t.Fatalf("seedMeeting PutRecording: %v", err)
	}
	return out
}

// mustDecode unmarshals and fails the test on error.
func mustDecode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %T: %v\nraw: %s", v, err, raw)
	}
	return v
}

// metaOf decodes the stored meta part.
func metaOf(t *testing.T, st *memKBStore, id string) docwriter.Meta {
	t.Helper()
	return mustDecode[docwriter.Meta](t, st.metaBytes(did(id)))
}

// segmentsOf decodes the stored segments part.
func segmentsOf(t *testing.T, st *memKBStore, id string) []docwriter.Segment {
	t.Helper()
	raw := st.segmentsBytes(did(id))
	if len(raw) == 0 {
		return nil
	}
	return mustDecode[[]docwriter.Segment](t, raw)
}

// bookOf decodes a stored book into the given value.
func bookOf[T any](t *testing.T, st *memKBStore, id string, book kbdoc.BookName) T {
	t.Helper()
	raw := st.bookBytes(did(id), book)
	return mustDecode[T](t, raw)
}

func ptr[T any](v T) *T { return &v }

// dayUpload is a minimal valid all-day upload anchored at 08:00 Shanghai.
func dayUpload(loc *time.Location) materialalgo.Upload {
	return materialalgo.Upload{
		Revision:  1,
		StartedAt: time.Date(2026, 11, 11, 8, 0, 0, 0, loc),
		Device:    "phone",
		Kind:      materialalgo.KindDay,
		Day:       "2026-11-11",
		TZ:        "Asia/Shanghai",
		Segments:  []materialalgo.Segment{{Start: 0, End: 1, Text: "全天一句"}},
	}
}
