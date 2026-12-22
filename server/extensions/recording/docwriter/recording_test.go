package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

func TestPutRecordingPreservesStoppedEndedAtWhenUploadOmitsEndedAt(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)

	initial := meetingUpload()
	initial.Revision = 1
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:       testDomain,
		Upload:   initial,
		Duration: 120,
		Complete: false,
	}); err != nil {
		t.Fatalf("initial PutRecording: %v", err)
	}

	stopAt := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	if _, err := svc.Stop(ctx, docwriter.StopRequest{ID: testDomain, At: stopAt}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stopped := metaOf(t, st, testDomain)
	wantEnd := initial.StartedAt.Add(120 * time.Second).UTC()
	if !stopped.EndedAt.Equal(wantEnd) {
		t.Fatalf("stopped EndedAt = %v, want %v", stopped.EndedAt, wantEnd)
	}

	// Trailing recorder upload with a newer revision and zero EndedAt must stay
	// complete and preserve the hub-stopped EndedAt.
	trailing := meetingUpload()
	trailing.Revision = 2
	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:       testDomain,
		Upload:   trailing,
		Duration: 120,
		Complete: false,
	})
	if err != nil {
		t.Fatalf("trailing PutRecording: %v", err)
	}
	if !out.Complete || !out.Stopped {
		t.Fatalf("trailing outcome = %+v, want complete+stopped", out)
	}
	after := metaOf(t, st, testDomain)
	if !after.Complete {
		t.Fatal("stopped recording lost Complete=true after trailing upload")
	}
	if !after.EndedAt.Equal(wantEnd) {
		t.Fatalf("stopped recording EndedAt = %v, want preserved %v", after.EndedAt, wantEnd)
	}

	// An explicit non-zero EndedAt from the recorder replaces the fallback end time.
	explicitEnd := initial.StartedAt.Add(150 * time.Second).UTC()
	finalUpload := meetingUpload()
	finalUpload.Revision = 3
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:       testDomain,
		Upload:   finalUpload,
		Duration: 150,
		EndedAt:  explicitEnd,
		Complete: true,
	}); err != nil {
		t.Fatalf("explicit EndedAt PutRecording: %v", err)
	}
	afterExplicit := metaOf(t, st, testDomain)
	if !afterExplicit.EndedAt.Equal(explicitEnd) {
		t.Fatalf("explicit EndedAt = %v, want %v", afterExplicit.EndedAt, explicitEnd)
	}
}

type createRaceStore struct {
	*memKBStore
	mu          sync.Mutex
	armed       bool
	onFirstRace func(ctx context.Context) error
}

func (s *createRaceStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.mu.Lock()
	fire := s.armed
	s.armed = false
	s.mu.Unlock()
	if fire {
		if err := s.onFirstRace(ctx); err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "concurrent create won"}
	}
	return s.memKBStore.Commit(ctx, c)
}

func TestPutRecordingCASRetryUpdatesCreatedFlag(t *testing.T) {
	t.Run("retry updates existing recording", func(t *testing.T) {
		ctx := context.Background()
		base := NewMemStore()
		seedSvc := newTestService(t, base)
		racer := &createRaceStore{
			memKBStore: base,
			armed:      true,
			onFirstRace: func(ctx context.Context) error {
				u := meetingUpload()
				u.Revision = 1
				_, err := seedSvc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 60})
				return err
			},
		}
		svc := newTestService(t, racer)
		u := meetingUpload()
		u.Revision = 2
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 90})
		if err != nil {
			t.Fatalf("PutRecording after create race: %v", err)
		}
		if out.Status != docwriter.StatusStored || !out.Changed {
			t.Fatalf("outcome = %+v, want stored+changed", out)
		}
		if out.Created {
			t.Fatal("PutRecording updated an existing recording after CAS retry; Created must be false")
		}
	})

	t.Run("retry becomes stale", func(t *testing.T) {
		ctx := context.Background()
		base := NewMemStore()
		seedSvc := newTestService(t, base)
		racer := &createRaceStore{
			memKBStore: base,
			armed:      true,
			onFirstRace: func(ctx context.Context) error {
				u := meetingUpload()
				u.Revision = 5
				_, err := seedSvc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 60})
				return err
			},
		}
		svc := newTestService(t, racer)
		u := meetingUpload()
		u.Revision = 2
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 90})
		if err != nil {
			t.Fatalf("PutRecording stale after create race: %v", err)
		}
		if out.Status != docwriter.StatusStale || out.Changed {
			t.Fatalf("outcome = %+v, want stale+unchanged", out)
		}
		if out.Created {
			t.Fatal("stale PutRecording after CAS retry must not report Created=true")
		}
	})
}

func TestPutRecordingTrimmedRejected(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	m := metaOf(t, st, testDomain)
	m.TrimmedAt = fixedClock.Add(24 * time.Hour)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	commitMetaRaw(t, st, testDomain, 1, append(raw, '\n'))

	calls := st.commitCalls
	u := meetingUpload()
	u.Revision = 2
	_, err = svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:       testDomain,
		Upload:   u,
		Duration: 120,
		Complete: true,
	})
	if !errors.Is(err, docwriter.ErrTranscriptExpired) {
		t.Fatalf("PutRecording on trimmed recording = %v, want ErrTranscriptExpired", err)
	}
	if st.commitCalls != calls {
		t.Fatalf("PutRecording on trimmed recording committed: calls %d -> %d", calls, st.commitCalls)
	}
}

func TestPutRecordingDueFlags(t *testing.T) {
	ctx := context.Background()

	t.Run("completed day recording does not trigger minutes or live title", func(t *testing.T) {
		_, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
		u := dayUpload(shanghai(t))
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
			ID:       "00000000-0000-4000-8000-000000000061",
			Upload:   u,
			Complete: true,
		})
		if err != nil {
			t.Fatalf("PutRecording day: %v", err)
		}
		if !out.DayRecapDue || out.MinutesDue || out.TitleDue {
			t.Fatalf("completed day outcome = %+v, want DayRecapDue=true MinutesDue=false TitleDue=false", out)
		}
	})

	t.Run("incomplete day recording does not trigger live title", func(t *testing.T) {
		_, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
		u := dayUpload(shanghai(t))
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
			ID:       "00000000-0000-4000-8000-000000000062",
			Upload:   u,
			Complete: false,
		})
		if err != nil {
			t.Fatalf("PutRecording incomplete day: %v", err)
		}
		if out.DayRecapDue || out.MinutesDue || out.TitleDue {
			t.Fatalf("incomplete day outcome = %+v, want all due flags false", out)
		}
	})

	t.Run("echo-only completed meeting does not trigger minutes or title", func(t *testing.T) {
		_, svc := newMemService(t)
		u := meetingUpload()
		u.Title = ""
		u.Segments = []materialalgo.Segment{{Start: 0, End: 5, Text: "Persona echo", Echo: true}}
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
			ID:       "00000000-0000-4000-8000-000000000063",
			Upload:   u,
			Complete: true,
		})
		if err != nil {
			t.Fatalf("PutRecording echo-only: %v", err)
		}
		if out.MinutesDue || out.TitleDue {
			t.Fatalf("echo-only outcome = %+v, want MinutesDue=false TitleDue=false", out)
		}
	})

	t.Run("completed unnamed meeting triggers minutes only, not live title", func(t *testing.T) {
		_, svc := newMemService(t)
		u := meetingUpload()
		u.Title = ""
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
			ID:       "00000000-0000-4000-8000-000000000064",
			Upload:   u,
			Complete: true,
		})
		if err != nil {
			t.Fatalf("PutRecording completed meeting: %v", err)
		}
		if !out.MinutesDue || out.TitleDue {
			t.Fatalf("completed meeting outcome = %+v, want MinutesDue=true TitleDue=false", out)
		}
	})

	t.Run("incomplete unnamed meeting triggers live title; calendar or web rename suppresses it", func(t *testing.T) {
		_, svc := newMemService(t)
		const id = "00000000-0000-4000-8000-000000000065"
		u := meetingUpload()
		u.Title = ""
		out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: id, Upload: u})
		if err != nil {
			t.Fatalf("PutRecording unnamed: %v", err)
		}
		if !out.TitleDue || out.MinutesDue {
			t.Fatalf("incomplete unnamed outcome = %+v, want TitleDue=true MinutesDue=false", out)
		}

		// Calendar title suppresses live title.
		uCal := meetingUpload()
		uCal.Revision = 2
		uCal.Title = ""
		uCal.Calendar = &materialalgo.Calendar{Title: "Weekly sync"}
		out, err = svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: id, Upload: uCal})
		if err != nil {
			t.Fatalf("PutRecording calendar: %v", err)
		}
		if out.TitleDue {
			t.Fatalf("calendar-titled outcome = %+v, want TitleDue=false", out)
		}

		// Web rename suppresses live title even when upload title and calendar are empty.
		if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: id, Title: "Owner title"}); err != nil {
			t.Fatalf("Rename: %v", err)
		}
		uRenamed := meetingUpload()
		uRenamed.Revision = 3
		uRenamed.Title = ""
		out, err = svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: id, Upload: uRenamed})
		if err != nil {
			t.Fatalf("PutRecording renamed: %v", err)
		}
		if out.TitleDue {
			t.Fatalf("web-renamed outcome = %+v, want TitleDue=false", out)
		}
	})
}

func TestPutRecordingCASRetryStaleClearsDueFlags(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	seedSvc := newTestService(t, base)
	// Seed rev 1 incomplete.
	u1 := meetingUpload()
	u1.Revision = 1
	u1.Title = ""
	if _, err := seedSvc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u1}); err != nil {
		t.Fatalf("seed rev 1: %v", err)
	}

	racer := &createRaceStore{
		memKBStore: base,
		armed:      true,
		onFirstRace: func(ctx context.Context) error {
			u5 := meetingUpload()
			u5.Revision = 5
			_, err := seedSvc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u5, Complete: false})
			return err
		},
	}
	svc := newTestService(t, racer)
	u2 := meetingUpload()
	u2.Revision = 2
	u2.Title = ""
	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u2, Complete: true})
	if err != nil {
		t.Fatalf("PutRecording stale after race: %v", err)
	}
	if out.Status != docwriter.StatusStale || out.Changed {
		t.Fatalf("outcome = %+v, want StatusStale Changed=false", out)
	}
	if out.Complete || out.MinutesDue || out.TitleDue || out.DayRecapDue {
		t.Fatalf("stale CAS-retry outcome leaked attempt-1 flags: %+v", out)
	}
}
