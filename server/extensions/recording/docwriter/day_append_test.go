package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

const dayID = "00000000-0000-4000-8000-000000000010"

func dayStart() time.Time {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(err)
	}
	return time.Date(2026, 11, 11, 8, 0, 0, 0, loc)
}

// seedDayCanonical builds the four-position day fixture: positions 1..3 hold
// 八点 / 八点零一 / 八点零三 and position 4 is an empty consumed slot. The
// later append inserts 补上的一句 at 08:01:30 as positional N=5, so the
// time-sorted segment order is Ns [1,2,5,3].
func seedDayCanonical(t *testing.T, ctx context.Context, svc *docwriter.Service) {
	t.Helper()
	u := materialalgo.Upload{
		Revision:  1,
		StartedAt: dayStart(),
		Device:    "phone",
		Kind:      materialalgo.KindDay,
		Day:       "2026-11-11",
		TZ:        "Asia/Shanghai",
		Segments: []materialalgo.Segment{
			{Start: 0, End: 5, Text: "八点"},
			{Start: 60, End: 65, Text: "八点零一"},
			{Start: 180, End: 185, Text: "八点零三"},
			{Start: 120, End: 121, Text: "   "}, // empty: consumes position 4
		},
	}
	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: dayID, Upload: u})
	if err != nil {
		t.Fatalf("seed day: %v", err)
	}
	if out.Next != 4 {
		t.Fatalf("seed Next = %d, want 4 raw positions", out.Next)
	}
}

func TestDayAppendCanonicalOrderAndGoldens(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
	seedDayCanonical(t, ctx, svc)

	from := 4
	out, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID: dayID,
		Append: materialalgo.Append{
			Base:     1,
			Revision: 2,
			From:     &from,
			Segments: []materialalgo.Segment{{Start: 90, End: 95, Text: "补上的一句"}},
		},
	})
	if err != nil {
		t.Fatalf("AppendDay: %v", err)
	}
	if !out.Changed || out.Next != 5 {
		t.Fatalf("out = %+v, want changed Next=5", out)
	}

	segs := segmentsOf(t, st, dayID)
	gotNs := make([]int, len(segs))
	gotTexts := make([]string, len(segs))
	for i, sg := range segs {
		gotNs[i] = sg.N
		gotTexts[i] = sg.Text
	}
	wantNs := []int{1, 2, 5, 3}
	if len(gotNs) != len(wantNs) {
		t.Fatalf("Ns = %v (%d segments), want %v", gotNs, len(gotNs), wantNs)
	}
	for i := range wantNs {
		if gotNs[i] != wantNs[i] {
			t.Fatalf("Ns = %v, want %v (time-sorted by start then position)", gotNs, wantNs)
		}
	}
	wantTexts := []string{"八点", "八点零一", "补上的一句", "八点零三"}
	for i := range wantTexts {
		if gotTexts[i] != wantTexts[i] {
			t.Fatalf("text order = %v, want %v", gotTexts, wantTexts)
		}
	}

	m := metaOf(t, st, dayID)
	if m.Next != 5 {
		t.Errorf("meta.Next = %d, want 5", m.Next)
	}
	if m.Segments != 4 {
		t.Errorf("meta.Segments = %d, want 4 (empty slot omitted)", m.Segments)
	}
	if m.Base != 1 || m.Revision != 2 {
		t.Errorf("base=%d revision=%d, want 1/2", m.Base, m.Revision)
	}
	if m.Name != "全天录音 2026-11-11" {
		t.Errorf("day name = %q", m.Name)
	}

	// The inserted line renders at 08:01:30 in the day's own zone.
	transcript := string(st.transcriptBytes(did(dayID)))
	if !containsLine(transcript, "- 08:01:30 补上的一句") {
		t.Fatalf("transcript missing 08:01:30 line:\n%s", transcript)
	}
	// The header carries the raw upload title (empty for this day fixture),
	// not the derived meta.name label; the date/time is the day zone clock.
	wantHeader := "# 录音 · 2026-11-11 08:00 · Asia/Shanghai\n\n"
	if !startsWith(transcript, wantHeader) {
		t.Fatalf("transcript header mismatch:\nwant prefix %q\ngot\n%s", wantHeader, transcript)
	}
}

func TestDayAppendPositionalDedupRetry(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))

	u := materialalgo.Upload{
		Revision:  1,
		StartedAt: dayStart(),
		Device:    "phone",
		Kind:      materialalgo.KindDay,
		Day:       "2026-11-11",
		TZ:        "Asia/Shanghai",
		Segments: []materialalgo.Segment{
			{Start: 0, End: 4, Text: "第一句"},
			{Start: 30, End: 34, Text: "第二句"},
		},
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: dayID, Upload: u}); err != nil {
		t.Fatal(err)
	}

	// Retried batch starts at From=0 and re-carries the two held positions plus
	// one genuinely new tail. Only the tail may land.
	from := 0
	_, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID: dayID,
		Append: materialalgo.Append{
			Base:     1,
			Revision: 2,
			From:     &from,
			Segments: []materialalgo.Segment{
				{Start: 0, End: 4, Text: "第一句"},
				{Start: 30, End: 34, Text: "第二句"},
				{Start: 60, End: 64, Text: "第三句"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	segs := segmentsOf(t, st, dayID)
	if len(segs) != 3 {
		t.Fatalf("segments = %d, want 3 after dedup append", len(segs))
	}
	if segs[2].Text != "第三句" || segs[2].N != 3 {
		t.Fatalf("new tail = %+v, want N=3 第三句", segs[2])
	}

	// Replaying the exact same append again is a positional no-op: no commit.
	calls := st.commitCalls
	out, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID: dayID,
		Append: materialalgo.Append{
			Base:     1,
			Revision: 2,
			From:     &from,
			Segments: []materialalgo.Segment{
				{Start: 0, End: 4, Text: "第一句"},
				{Start: 30, End: 34, Text: "第二句"},
				{Start: 60, End: 64, Text: "第三句"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed {
		t.Fatal("replayed positional append must report Changed=false")
	}
	if st.commitCalls != calls {
		t.Fatalf("noop append must not commit: calls %d -> %d", calls, st.commitCalls)
	}
}

func TestDayAppendGuardErrors(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
	seedDayCanonical(t, ctx, svc)

	from := 4
	// Wrong base (revision must still be above base to pass CheckAppend).
	_, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID:     dayID,
		Append: materialalgo.Append{Base: 99, Revision: 100, From: &from},
	})
	var baseErr docwriter.BaseChangedError
	if !errors.As(err, &baseErr) {
		t.Fatalf("want BaseChangedError, got %T: %v", err, err)
	}
	if baseErr.Base != 1 || baseErr.Next != 4 {
		t.Fatalf("base error = %+v, want Base1 Next4", baseErr)
	}

	// Gap: From beyond Next.
	big := 9
	_, err = svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID:     dayID,
		Append: materialalgo.Append{Base: 1, Revision: 3, From: &big},
	})
	var gapErr docwriter.SegmentsGapError
	if !errors.As(err, &gapErr) {
		t.Fatalf("want SegmentsGapError, got %T: %v", err, err)
	}

	// Meeting record is not a day.
	meetingID := "00000000-0000-4000-8000-000000000011"
	seedMeeting(t, ctx, svc, meetingID)
	_, err = svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID:     docwriter.RecordID(meetingID),
		Append: materialalgo.Append{Base: 1, Revision: 2, From: &from},
	})
	if !errors.Is(err, docwriter.ErrNotDay) {
		t.Fatalf("want ErrNotDay, got %v", err)
	}
}

func TestDayAppendTrimmedReturnsStatusExpiredBeforeNotDay(t *testing.T) {
	t.Run("trimmed day returns expired status with stored revision and next", func(t *testing.T) {
		ctx := context.Background()
		st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
		seedDayCanonical(t, ctx, svc)

		// Mark the day recording trimmed (as retention expiration does) while
		// clearing segments.json so the stored segment body is empty.
		m := metaOf(t, st, dayID)
		m.TrimmedAt = fixedClock.Add(24 * time.Hour)
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     did(dayID),
			BaseRevision: 1,
			Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMeta, Content: append(raw, '\n')},
				{Kind: kbdoc.DocSegments, Content: []byte("[]\n")},
			},
		}); err != nil {
			t.Fatalf("seed trimmed day: %v", err)
		}

		calls := st.commitCalls
		from := 4
		out, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
			ID:       dayID,
			Complete: true,
			Append: materialalgo.Append{
				Base:     1,
				Revision: 2,
				From:     &from,
				Segments: []materialalgo.Segment{{Start: 200, End: 205, Text: "late retry after trim"}},
			},
		})
		if err != nil {
			t.Fatalf("AppendDay on trimmed day returned error %v, want nil with StatusExpired", err)
		}
		if out.Status != docwriter.StatusExpired {
			t.Fatalf("out.Status = %q, want %q", out.Status, docwriter.StatusExpired)
		}
		if out.Changed || out.Replayed || out.DayRecapDue {
			t.Fatalf("out flags = %+v, want Changed=false Replayed=false DayRecapDue=false", out)
		}
		if out.Revision != 2 || out.Base != 1 || out.Next != 4 {
			t.Fatalf("out = %+v, want Revision=2 Base=1 Next=4", out)
		}
		if st.commitCalls != calls {
			t.Fatalf("AppendDay on trimmed day committed: calls %d -> %d", calls, st.commitCalls)
		}
	})

	t.Run("trimmed non-day returns expired before not_day", func(t *testing.T) {
		ctx := context.Background()
		st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
		meetingID := "00000000-0000-4000-8000-000000000012"
		seedMeeting(t, ctx, svc, meetingID)

		m := metaOf(t, st, meetingID)
		m.TrimmedAt = fixedClock.Add(24 * time.Hour)
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		commitMetaRaw(t, st, meetingID, 1, append(raw, '\n'))

		calls := st.commitCalls
		from := 0
		out, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
			ID: docwriter.RecordID(meetingID),
			Append: materialalgo.Append{
				Base:     1,
				Revision: 2,
				From:     &from,
			},
		})
		if err != nil {
			t.Fatalf("AppendDay on trimmed non-day returned error %v, want nil with StatusExpired before ErrNotDay", err)
		}
		if out.Status != docwriter.StatusExpired {
			t.Fatalf("out.Status = %q, want %q", out.Status, docwriter.StatusExpired)
		}
		if out.Changed || out.Revision != 2 || out.Next != 0 {
			t.Fatalf("out = %+v, want Changed=false Revision=2 Next=0", out)
		}
		if st.commitCalls != calls {
			t.Fatalf("AppendDay on trimmed non-day committed: calls %d -> %d", calls, st.commitCalls)
		}
	})
}

type dayAppendCASStore struct {
	*memKBStore
	onFirstCommit func()
	fired         bool
}

func (s *dayAppendCASStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if !s.fired && s.onFirstCommit != nil {
		s.fired = true
		s.onFirstCommit()
	}
	return s.memKBStore.Commit(ctx, c)
}

func TestDayAppendNoopResetsFlagsAndPreservesStopped(t *testing.T) {
	t.Run("noop on stopped day preserves Stopped", func(t *testing.T) {
		ctx := context.Background()
		st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
		seedDayCanonical(t, ctx, svc)

		from := 4
		req := docwriter.AppendDayRequest{
			ID:       dayID,
			Complete: true,
			Append: materialalgo.Append{
				Base:     1,
				Revision: 2,
				From:     &from,
				Segments: []materialalgo.Segment{{Start: 200, End: 205, Text: "final line"}},
			},
		}
		if _, err := svc.AppendDay(ctx, req); err != nil {
			t.Fatalf("first AppendDay: %v", err)
		}
		// Mark recording hub-stopped at revision 2.
		m := metaOf(t, st, dayID)
		m.StoppedAt = fixedClock.Add(time.Minute)
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		commitMetaRaw(t, st, dayID, 2, append(raw, '\n'))

		// Replay the exact same append -> positional noop.
		out, err := svc.AppendDay(ctx, req)
		if err != nil {
			t.Fatalf("replay AppendDay: %v", err)
		}
		if out.Changed || !out.Stopped || out.DayRecapDue {
			t.Fatalf("noop out = %+v, want Changed=false Stopped=true DayRecapDue=false", out)
		}
	})

	t.Run("CAS retry hitting noop clears DayRecapDue", func(t *testing.T) {
		ctx := context.Background()
		base := NewMemStore()
		base.now = func() time.Time { return fixedClock }
		wrapper := &dayAppendCASStore{memKBStore: base}
		svc := docwriter.New(wrapper, docwriter.WithClock(func() time.Time { return fixedClock }), docwriter.WithZone(shanghai(t)))
		peer := docwriter.New(base, docwriter.WithClock(func() time.Time { return fixedClock }), docwriter.WithZone(shanghai(t)))

		seedDayCanonical(t, ctx, peer)
		from := 4
		req := docwriter.AppendDayRequest{
			ID:       dayID,
			Complete: true,
			Append: materialalgo.Append{
				Base:     1,
				Revision: 2,
				From:     &from,
				Segments: []materialalgo.Segment{{Start: 200, End: 205, Text: "concurrent final"}},
			},
		}
		wrapper.onFirstCommit = func() {
			if _, err := peer.AppendDay(ctx, req); err != nil {
				t.Errorf("concurrent peer AppendDay: %v", err)
			}
		}

		out, err := svc.AppendDay(ctx, req)
		if err != nil {
			t.Fatalf("AppendDay after CAS conflict: %v", err)
		}
		if out.Changed || out.DayRecapDue {
			t.Fatalf("CAS-retry noop out = %+v, want Changed=false DayRecapDue=false", out)
		}
	})
}

func containsLine(s, line string) bool {
	for _, l := range splitLines(s) {
		if l == line {
			return true
		}
	}
	return false
}

func startsWith(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
