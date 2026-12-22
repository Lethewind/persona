package meetingroom

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

func TestStopFrameDeliveredThenEndMeeting(t *testing.T) {
	docs := &fakeDocs{out: &docwriter.WriteOutcome{Changed: true, Stopped: true}}
	sessions := newFakeSessions()
	agents := &fakeAgents{stopAnswer: true}
	summaries := &fakeSummaries{}
	titles := &fakeTitles{}
	s := New(WithDocs(docs), WithSessions(sessions), WithAgents(agents), WithSummaries(summaries), WithTitles(titles))

	ctx := context.Background()
	out, err := s.StopMeeting(ctx, "rec1", StopOptions{Machine: "m", Session: "room-s", TriggerMinutes: true, TriggerTitles: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StopStopping || out.Changed != true {
		t.Fatalf("stop out = %+v", out)
	}
	if docs.stopCount() != 0 {
		t.Fatalf("docs closed before grace: stops = %d", docs.stopCount())
	}
	if summaries.calls != 0 || titles.calls != 0 {
		t.Fatal("triggers must wait for the grace EndMeeting")
	}

	// A repeated stop inside the grace window is still stopping and must not
	// close the document or send another frame.
	again, err := s.StopMeeting(ctx, "rec1", StopOptions{Machine: "m", Session: "room-s"})
	if err != nil {
		t.Fatal(err)
	}
	if again.State != StopStopping || again.Changed {
		t.Fatalf("repeated stop = %+v", again)
	}
	if docs.stopCount() != 0 || len(agents.stopFrames) != 1 {
		t.Fatalf("repeated stop closed doc or resent frame: docs=%d frames=%v", docs.stopCount(), agents.stopFrames)
	}

	out2, err := s.EndMeeting(ctx, "rec1", StopOptions{TriggerMinutes: true, TriggerTitles: true})
	if err != nil {
		t.Fatal(err)
	}
	if out2.State != StopEnded || !out2.Minutes || !out2.Titles {
		t.Fatalf("end outcome = %+v", out2)
	}
	if docs.stopCount() != 1 {
		t.Fatalf("hubEnd stops = %d", docs.stopCount())
	}
	if summaries.calls != 1 || titles.calls != 1 {
		t.Fatalf("triggers minutes=%d titles=%d", summaries.calls, titles.calls)
	}
	if len(sessions.dropped) != 1 || sessions.dropped[0] != "room-s" {
		t.Fatalf("guest drops = %v, want the real room session room-s", sessions.dropped)
	}
}

func TestStopAlreadyClosedIsIdempotent(t *testing.T) {
	docs := &fakeDocs{out: &docwriter.WriteOutcome{Changed: false}}
	sessions := newFakeSessions()
	s := New(WithDocs(docs), WithSessions(sessions))
	out, err := s.StopMeeting(context.Background(), "rec2", StopOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StopEnded || out.Changed {
		t.Fatalf("out = %+v", out)
	}
	if docs.stopCount() != 1 {
		t.Fatal("Stop called once")
	}
	if len(sessions.dropped) != 1 {
		t.Fatal("idempotent stop still forgets the room binding")
	}
}

func TestStopNoLiveFrameEndsNow(t *testing.T) {
	docs := &fakeDocs{}
	agents := &fakeAgents{stopAnswer: false}
	sessions := newFakeSessions()
	s := New(WithDocs(docs), WithAgents(agents), WithSessions(sessions))
	out, err := s.StopMeeting(context.Background(), "rec3", StopOptions{Machine: "m", Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StopEnded || !out.Changed {
		t.Fatalf("out = %+v", out)
	}
	if len(sessions.dropped) != 1 {
		t.Fatal("room binding must be dropped on hub end")
	}
}

func TestStopDocsErrorPropagates(t *testing.T) {
	docs := &fakeDocs{stopErr: errors.New("read only")}
	s := New(WithDocs(docs))
	if _, err := s.StopMeeting(context.Background(), "r", StopOptions{}); err == nil {
		t.Fatal("want docs error")
	}
}

func TestStopConcurrentIdempotent(t *testing.T) {
	docs := &fakeDocs{out: &docwriter.WriteOutcome{Changed: true}}
	sessions := newFakeSessions()
	agents := &fakeAgents{stopAnswer: false}
	s := New(WithDocs(docs), WithSessions(sessions), WithAgents(agents))
	done := make(chan struct{}, 16)
	for i := 0; i < 16; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			_, _ = s.StopMeeting(context.Background(), "rec-race", StopOptions{})
		}()
	}
	for i := 0; i < 16; i++ {
		<-done
	}
	// Docs fake counts calls; the real writer is CAS-idempotent. Here we only
	// assert no race and every call returned via the fake.
	if docs.stopCount() != 16 {
		t.Fatalf("stops = %d", docs.stops)
	}
}
