package meetingroom

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func newPendingFollowupService(t *testing.T, finder FollowupFinder) (*Service, *fakeAgents) {
	t.Helper()
	agents := &fakeAgents{startRes: startResult{Machine: "m1", Session: "fu-new"}}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	opts := []Option{WithAgents(agents), WithSettings(settings)}
	if finder != nil {
		opts = append(opts, WithFollowupFinder(finder))
	}
	return New(opts...), agents
}

func TestFollowupPendingSameOpVerifiesConversation(t *testing.T) {
	calls := 0
	finder := FollowupFinderFunc(func(_ context.Context, recordingID, machine, session string) (FollowupLocation, bool, error) {
		calls++
		if recordingID != "rec-1" || machine != "m1" || session != "fu-pending" {
			t.Fatalf("lookup args = %q %q %q", recordingID, machine, session)
		}
		return FollowupLocation{Machine: "m1", Session: "fu-real"}, true, nil
	})
	s, agents := newPendingFollowupService(t, finder)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-pending", Pending: true, OpID: "msg-1"})

	got, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "msg-1", Text: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || got.Session != "fu-real" {
		t.Fatalf("result = %+v, want the found conversation", got)
	}
	if calls != 1 {
		t.Fatalf("finder calls = %d", calls)
	}
	starts, sends, _, _ := agents.calls()
	if len(starts) != 0 || len(sends) != 0 {
		t.Fatalf("starts=%d sends=%d, want neither", len(starts), len(sends))
	}
	if rec := s.followups.Get("rec-1"); rec == nil || rec.Pending || rec.Session != "fu-real" {
		t.Fatalf("stored record = %+v", rec)
	}
}

func TestFollowupPendingSameOpMissingStartsAgain(t *testing.T) {
	calls := 0
	finder := FollowupFinderFunc(func(context.Context, string, string, string) (FollowupLocation, bool, error) {
		calls++
		return FollowupLocation{}, false, nil
	})
	s, agents := newPendingFollowupService(t, finder)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-pending", Pending: true, OpID: "msg-1"})

	got, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "msg-1", Text: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Created || got.Session != "fu-new" {
		t.Fatalf("result = %+v", got)
	}
	if calls != 1 {
		t.Fatalf("finder calls = %d", calls)
	}
	starts, sends, _, _ := agents.calls()
	if len(starts) != 1 || len(sends) != 0 {
		t.Fatalf("starts=%d sends=%d, want one fresh creation", len(starts), len(sends))
	}
}

func TestFollowupPendingDifferentOpFoundAdoptsThenSpeaks(t *testing.T) {
	finder := FollowupFinderFunc(func(context.Context, string, string, string) (FollowupLocation, bool, error) {
		return FollowupLocation{Machine: "m1", Session: "fu-real"}, true, nil
	})
	s, agents := newPendingFollowupService(t, finder)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-pending", Pending: true, OpID: "op-a"})

	got, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "op-b", Text: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Created || got.Session != "fu-real" {
		t.Fatalf("result = %+v, want adopted existing conversation", got)
	}
	starts, sends, spoke, _ := agents.calls()
	if len(starts) != 0 || len(sends) != 1 || len(spoke) != 1 {
		t.Fatalf("starts=%d sends=%d spoke=%d", len(starts), len(sends), len(spoke))
	}
	if len(agents.order) != 2 || agents.order[0] != "spoke" || agents.order[1] != "send" {
		t.Fatalf("call order = %v, want spoke before send", agents.order)
	}
}

func TestFollowupPendingLookupErrorLeavesRecordAndDoesNotSend(t *testing.T) {
	boom := errors.New("origins unavailable")
	finder := FollowupFinderFunc(func(context.Context, string, string, string) (FollowupLocation, bool, error) {
		return FollowupLocation{}, false, boom
	})
	s, agents := newPendingFollowupService(t, finder)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-pending", Pending: true, OpID: "msg-1"})

	if _, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "msg-1", Text: "one"}); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want lookup error", err)
	}
	if rec := s.followups.Get("rec-1"); rec == nil || !rec.Pending {
		t.Fatalf("pending record was replaced: %+v", rec)
	}
	starts, sends, _, _ := agents.calls()
	if len(starts) != 0 || len(sends) != 0 {
		t.Fatalf("starts=%d sends=%d after failed lookup", len(starts), len(sends))
	}
}

func TestFollowupPendingWithoutFinderFailsClosed(t *testing.T) {
	s, agents := newPendingFollowupService(t, nil)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-pending", Pending: true, OpID: "msg-1"})

	if _, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "msg-1", Text: "one"}); !errors.Is(err, ErrPortMissing) {
		t.Fatalf("error = %v, want ErrPortMissing", err)
	}
	starts, sends, _, _ := agents.calls()
	if len(starts) != 0 || len(sends) != 0 {
		t.Fatalf("starts=%d sends=%d without a finder", len(starts), len(sends))
	}
}

func TestFollowupExistingConversationUserSpokeBeforeSend(t *testing.T) {
	s, agents := newPendingFollowupService(t, nil)
	s.followups.Set("rec-1", &followupState{Machine: "m1", Session: "fu-existing", OpID: "old-op"})

	if _, err := s.SendFollowup(context.Background(), followupInput{MeetingID: "rec-1", MessageID: "new-op", Text: "later"}); err != nil {
		t.Fatal(err)
	}
	if len(agents.order) != 2 || agents.order[0] != "spoke" || agents.order[1] != "send" {
		t.Fatalf("order = %v, want spoke then send", agents.order)
	}
	if agents.spoke[0] != "m1/fu-existing" {
		t.Fatalf("spoke target = %q", agents.spoke[0])
	}
}

func TestFollowupSeedHeaderPrivacyAndTrimmedMinutesOnly(t *testing.T) {
	in := followupInput{
		MeetingID:  "rec-123",
		Title:      "Weekly",
		Minutes:    "DECISION-MINUTES-ONLY",
		Topics:     []string{"TOPIC-MUST-GO"},
		Highlights: []string{"HIGHLIGHT-MUST-GO"},
		AnsweredQA: []string{"QA-MUST-GO"},
		PhotosText: "PHOTO-MUST-GO",
		Transcript: "TRANSCRIPT-MUST-GO",
		Trimmed:    true,
		PrivateSet: true,
		Private:    true,
	}
	seed := FollowupSeed(in)
	for _, want := range []string{
		"Recording: rec-123",
		"Private: yes: never material for later meetings",
		"kb_search (kind=recordings) and kb_get",
		"DECISION-MINUTES-ONLY",
		"only the minutes are kept",
	} {
		if !strings.Contains(seed, want) {
			t.Fatalf("seed missing %q:\n%s", want, seed)
		}
	}
	for _, banned := range []string{"TOPIC-MUST-GO", "HIGHLIGHT-MUST-GO", "QA-MUST-GO", "PHOTO-MUST-GO", "TRANSCRIPT-MUST-GO"} {
		if strings.Contains(seed, banned) {
			t.Fatalf("trimmed seed contains %q:\n%s", banned, seed)
		}
	}

	public := FollowupSeed(followupInput{MeetingID: "r", PrivateSet: true, Private: false})
	if !strings.Contains(public, "Private: no\n") {
		t.Fatalf("public private mark missing:\n%s", public)
	}
	unchosen := FollowupSeed(followupInput{MeetingID: "r"})
	if !strings.Contains(unchosen, "Private: not chosen (counts as private)") {
		t.Fatalf("unchosen private mark missing:\n%s", unchosen)
	}
	override := FollowupSeed(followupInput{MeetingID: "meeting-key", RecordingID: "recording-key"})
	if !strings.Contains(override, "Recording: recording-key") {
		t.Fatalf("explicit recording id missing:\n%s", override)
	}
}
