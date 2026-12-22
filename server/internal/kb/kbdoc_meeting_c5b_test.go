package kb

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The narrow meeting-book transport keeps the extension's durable follow-up state and internal capture identity in
// the same meeting.json book and CAS revisions as the in-Core writer.
func TestKBDocMeetingFollowupAndCaptureStayInLegacyBook(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	kbdocSeed(t, e, recID, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC), "meeting")

	first := []byte(`{
		"followup":{"session_id":"followup-session","pending":true,"op_id":"followup-op"},
		"capture":{"kind":"lark","meeting_id":"meeting-1","page_token":"page-2","card_message_id":"om-card"}
	}`)
	rev, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{Book: kbdoc.BookMeeting, Revision: 0, Data: first})
	if err != nil {
		t.Fatalf("persist pending followup and capture: %v", err)
	}
	var meeting recordingwire.Meeting
	if err := json.Unmarshal(first, &meeting); err != nil {
		t.Fatal(err)
	}
	meeting.Followup.Pending = false
	second, err := json.Marshal(meeting)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{Book: kbdoc.BookMeeting, Revision: rev, Data: second}); err != nil {
		t.Fatalf("settle followup: %v", err)
	}
	patch, err := k.ReadBook(ctx, kbdoc.DomainID(recID), kbdoc.BookMeeting)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(patch.Data, &meeting); err != nil {
		t.Fatal(err)
	}
	if meeting.Followup == nil || meeting.Followup.Pending || meeting.Followup.SessionID != "followup-session" || meeting.Followup.OpID != "followup-op" {
		t.Fatalf("followup = %+v", meeting.Followup)
	}
	if meeting.Capture == nil || meeting.Capture.PageToken != "page-2" || meeting.Capture.MeetingID != "meeting-1" || meeting.Capture.CardMessageID != "om-card" {
		t.Fatalf("capture = %+v", meeting.Capture)
	}
	if _, err := os.Stat(e.Store.Path(KindRecording, recID, "meeting.json")); err != nil {
		t.Fatalf("legacy meeting.json layout was not preserved: %v", err)
	}
}
