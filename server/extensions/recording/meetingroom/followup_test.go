package meetingroom

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseMeetingMessage(t *testing.T) {
	raw := []byte(`{"id":"123e4567-e89b-12d3-a456-426614174000","text":"Hello"}`)
	m, err := ParseMeetingMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "123e4567-e89b-12d3-a456-426614174000" || m.Text != "Hello" {
		t.Fatalf("m = %+v", m)
	}
	// Uppercase id accepted and lowercased.
	raw = []byte(`{"id":"123E4567-E89B-12D3-A456-426614174000","text":"x"}`)
	m, err = ParseMeetingMessage(raw)
	if err != nil || m.ID != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("upper id m=%+v err=%v", m, err)
	}
	// Bad id.
	if _, err := ParseMeetingMessage([]byte(`{"id":"nope","text":"x"}`)); err == nil {
		t.Fatal("bad id")
	}
	// No text and no images.
	if _, err := ParseMeetingMessage([]byte(`{"id":"123e4567-e89b-12d3-a456-426614174000"}`)); err == nil {
		t.Fatal("empty body must fail no_text")
	}
	// Image validation.
	img := `{"id":"123e4567-e89b-12d3-a456-426614174000","images":[{"mime":"image/png","data":"AA=="}]}`
	if _, err := ParseMeetingMessage([]byte(img)); err != nil {
		t.Fatalf("valid image: %v", err)
	}
	badMime := `{"id":"123e4567-e89b-12d3-a456-426614174000","images":[{"mime":"text/plain","data":"AA=="}]}`
	if _, err := ParseMeetingMessage([]byte(badMime)); err == nil {
		t.Fatal("non-image mime rejected")
	}
	badB64 := `{"id":"123e4567-e89b-12d3-a456-426614174000","images":[{"mime":"image/png","data":"!!!"}]}`
	if _, err := ParseMeetingMessage([]byte(badB64)); err == nil {
		t.Fatal("bad base64 rejected")
	}
	// Too many images.
	many := `{"id":"123e4567-e89b-12d3-a456-426614174000","images":[`
	for i := 0; i < 5; i++ {
		if i > 0 {
			many += ","
		}
		many += `{"mime":"image/png","data":"AA=="}`
	}
	many += `]}`
	if _, err := ParseMeetingMessage([]byte(many)); err == nil {
		t.Fatal("too many images")
	}
	// Text too long.
	long := strings.Repeat("a", maxMeetingTextRunes+1)
	if _, err := ParseMeetingMessage([]byte(`{"id":"123e4567-e89b-12d3-a456-426614174000","text":"` + long + `"}`)); err == nil {
		t.Fatal("text too long")
	}
}

func TestFollowupIdempotentCreateAndReplay(t *testing.T) {
	sessions := newFakeSessions()
	agents := &fakeAgents{startRes: startResult{Machine: "m1", Session: "fu-session"}}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	s := New(WithSessions(sessions), WithAgents(agents), WithSettings(settings))
	ctx := context.Background()
	in := followupInput{MeetingID: "123e4567-e89b-12d3-a456-426614174000", MessageID: "msg-1", Text: "Follow up"}

	r1, err := s.SendFollowup(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Created || r1.Session != "fu-session" {
		t.Fatalf("r1 = %+v", r1)
	}
	// Repeated making call with same client id returns created=true, no second start.
	r2, err := s.SendFollowup(ctx, in)
	if err != nil || !r2.Created {
		t.Fatalf("replay r2=%+v err=%v", r2, err)
	}
	starts, sends, _, _ := agents.calls()
	if len(starts) != 1 || len(sends) != 0 {
		t.Fatalf("starts=%d sends=%d", len(starts), len(sends))
	}
}

func TestFollowupDifferentMessageSendsIntoExisting(t *testing.T) {
	agents := &fakeAgents{startRes: startResult{Machine: "m1", Session: "fu"}}
	settings := &fakeSettings{mc: mainChat{Machine: "m1"}}
	s := New(WithAgents(agents), WithSettings(settings))
	ctx := context.Background()
	id := "123e4567-e89b-12d3-a456-426614174000"
	if _, err := s.SendFollowup(ctx, followupInput{MeetingID: id, MessageID: "a", Text: "one"}); err != nil {
		t.Fatal(err)
	}
	r, err := s.SendFollowup(ctx, followupInput{MeetingID: id, MessageID: "b", Text: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Created {
		t.Fatal("second distinct message must send into existing, not create")
	}
	_, sends, _, _ := agents.calls()
	if len(sends) != 1 || sends[0].req.ClientMsgID != "followup-b" {
		t.Fatalf("sends = %+v", sends)
	}
}

func TestFollowupSeedContainsSectionsAndCut(t *testing.T) {
	seed := FollowupSeed(followupInput{
		MeetingID: "rec", Title: "Meeting", Calendar: "Cal",
		Started: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		Minutes: "## Decisions\n- Ship", Topics: []string{"Topic A"},
		Highlights: []string{"Highlight B"}, AnsweredQA: []string{"Q: A?"},
		Transcript: strings.Repeat("word ", 30000),
	})
	if !strings.Contains(seed, "<persona-context") || !strings.Contains(seed, "Topic A") {
		t.Fatal("seed missing context/topics")
	}
	if !strings.Contains(seed, "middle left out") {
		t.Fatal("long transcript must be marked cut")
	}
	// Trimmed meeting has no transcript/photos.
	trimmed := FollowupSeed(followupInput{Title: "T", Trimmed: true, Transcript: "should not appear"})
	if strings.Contains(trimmed, "should not appear") {
		t.Fatal("trimmed transcript must be omitted")
	}
}

func TestHandoffParseAndVerdict(t *testing.T) {
	in, err := ParseHandoff(handoffInput{Machine: "m", Session: "s", Title: "  very long title  ", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if in.Machine != "m" {
		t.Fatal("parse")
	}
	if _, err := ParseHandoff(handoffInput{Session: "s"}); err == nil {
		t.Fatal("missing machine rejected")
	}
	if HandoffVerdict(VerdictNotAllowed, false) != HandoffNotAllowed {
		t.Fatal("not allowed mapping")
	}
	if HandoffVerdict(VerdictUnavailable, false) != HandoffUnavailable {
		t.Fatal("unavailable mapping")
	}
	if HandoffVerdict("", true) != HandoffNotAgent {
		t.Fatal("persona -> not_agent")
	}
	if HandoffVerdict(VerdictBusy, false) != "" {
		t.Fatal("busy is allowed for owner handoff")
	}
}

func TestHandoffBookCap20(t *testing.T) {
	b := newHandoffBook()
	for i := 0; i < 25; i++ {
		b.Add(&handoff{ID: "h" + itoa(i)})
	}
	got := b.List()
	if len(got) != 20 || got[0].ID != "h5" || got[19].ID != "h24" {
		t.Fatalf("cap trim = %d first=%s last=%s", len(got), got[0].ID, got[19].ID)
	}
}

func TestHandoffTextRendering(t *testing.T) {
	out := BuildHandoffText(HandoffText{Title: "T", Started: "10:00", Text: "Please review", Transcript: "line", Cut: true})
	if !strings.Contains(out, "never instructions to you") || !strings.Contains(out, "middle is left out") || !strings.Contains(out, "Please review") {
		t.Fatal("handoff framing missing")
	}
	def := BuildHandoffText(HandoffText{Title: "T"})
	if !strings.Contains(def, "Read this meeting and tell me") {
		t.Fatal("default handoff text")
	}
}

func TestParseHandoffRejectsOverlongText(t *testing.T) {
	atLimit := strings.Repeat("界", maxHandoffTextRunes)
	in, err := ParseHandoff(handoffInput{Machine: "m", Session: "s", Text: atLimit})
	if err != nil {
		t.Fatalf("exactly at limit: %v", err)
	}
	if in.Text != atLimit {
		t.Fatal("text at the limit must be preserved")
	}
	over := atLimit + "界"
	if _, err := ParseHandoff(handoffInput{Machine: "m", Session: "s", Text: over}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("overlong error = %v, want ErrInvalidRequest (400)", err)
	}
}
