package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

func TestMeetingStatePatchesPreserveUnknownFieldsAndRecoverFollowup(t *testing.T) {
	ctx := context.Background()
	store, svc := newMemService(t)
	const id = testDomain
	put, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(id), Upload: meetingUpload()})
	if err != nil {
		t.Fatal(err)
	}
	// A field this writer does not model must survive every surgical patch.
	if _, err := store.Commit(ctx, kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: put.Revision,
		Docs: []kbdoc.DocPart{{
			Kind:     kbdoc.DocMeeting,
			Content:  []byte(`{"future_unmodeled":{"keep":true}}`),
			Revision: 0,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	pending := &docwriter.MeetingFollowup{MachineID: "m1", SessionID: "fu-1", Pending: true, OpID: "msg-1"}
	if _, err := svc.WriteMeetingFollowup(ctx, id, pending); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAttendance(ctx, id, "listener"); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateCapturePageToken(ctx, id, "page-2"); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateCaptureCard(ctx, id, "card-1", "chat-1"); err != nil {
		t.Fatal(err)
	}

	part, err := store.ReadPart(ctx, did(id), kbdoc.DocMeeting)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(part.Content, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["future_unmodeled"]; !ok {
		t.Fatalf("unmodeled meeting field was dropped: %s", part.Content)
	}
	var room struct {
		Attendance string `json:"attendance"`
	}
	if err := json.Unmarshal(top["room"], &room); err != nil || room.Attendance != "listener" {
		t.Fatalf("room = %s (%v)", top["room"], err)
	}
	var capture struct {
		PageToken     string `json:"page_token"`
		CardMessageID string `json:"card_message_id"`
		CardChatID    string `json:"card_chat_id"`
	}
	if err := json.Unmarshal(top["capture"], &capture); err != nil {
		t.Fatal(err)
	}
	if capture.PageToken != "page-2" || capture.CardMessageID != "card-1" || capture.CardChatID != "chat-1" {
		t.Fatalf("capture = %+v", capture)
	}

	// A new Service over the same store simulates a process restart.
	restarted := newTestService(t, store)
	got, err := restarted.ReadMeetingFollowup(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Pending || got.OpID != "msg-1" || got.SessionID != "fu-1" {
		t.Fatalf("recovered follow-up = %+v", got)
	}
	made := &docwriter.MeetingFollowup{MachineID: "m1", SessionID: "fu-1", OpID: "msg-1"}
	if _, err := restarted.WriteMeetingFollowup(ctx, id, made); err != nil {
		t.Fatal(err)
	}
	got, err = restarted.ReadMeetingFollowup(ctx, id)
	if err != nil || got == nil || got.Pending {
		t.Fatalf("settled follow-up = %+v, err=%v", got, err)
	}

	terminal, err := restarted.RecordingTerminal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if terminal.Complete || terminal.Stopped || !terminal.EndedAt.IsZero() {
		t.Fatalf("initial terminal = %+v", terminal)
	}
	if _, err := restarted.Stop(ctx, docwriter.StopRequest{ID: docwriter.RecordID(id)}); err != nil {
		t.Fatal(err)
	}
	terminal, err = restarted.RecordingTerminal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !terminal.Complete || !terminal.Stopped || terminal.EndedAt.IsZero() {
		t.Fatalf("stopped terminal = %+v", terminal)
	}
}

func TestSaveLiveProjectionRequiresCapabilityAndDelegates(t *testing.T) {
	ctx := context.Background()
	store, svc := newMemService(t)
	if err := svc.SaveLiveProjection(ctx, testDomain, []docwriter.Segment{{Text: "hello"}}); !errors.Is(err, docwriter.ErrLiveLogUnavailable) {
		t.Fatalf("error = %v, want ErrLiveLogUnavailable", err)
	}

	live := &recordingLiveStore{memKBStore: store}
	svc2 := newTestService(t, live)
	segs := []docwriter.Segment{{Start: 0, End: 1, Text: "hello"}}
	if err := svc2.SaveLiveProjection(ctx, testDomain, segs); err != nil {
		t.Fatal(err)
	}
	if live.id != did(testDomain) || len(live.segs) != 1 || live.segs[0].Text != "hello" {
		t.Fatalf("delegated id=%q segs=%+v", live.id, live.segs)
	}
}

type recordingLiveStore struct {
	*memKBStore
	id   kbdoc.DomainID
	segs []docwriter.Segment
}

func (s *recordingLiveStore) SaveLiveProjection(_ context.Context, id kbdoc.DomainID, segs []docwriter.Segment) error {
	s.id = id
	s.segs = append([]docwriter.Segment(nil), segs...)
	return nil
}
