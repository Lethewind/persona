package meetingroom

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

func TestBuildFeedBatchSelection(t *testing.T) {
	segs := []livealgo.Segment{
		{Start: 0, End: 1, Text: "one"},
		{Start: 1, End: 2, Text: "two"},
	}
	asks := []*liveAsk{
		{ID: "a1", State: AskAnswered, Answer: "ans1"},
		{ID: "a2", State: AskPending},
	}
	b := BuildFeedBatch(FeedBatchInput{Segments: segs, Asks: asks, Fresh: true})
	if b.Upto != 2 || len(b.Lines) != 2 {
		t.Fatalf("batch = %+v", b)
	}
	if len(b.Answers) != 1 || b.Answers[0].Answer != "ans1" {
		t.Fatalf("answers = %+v", b.Answers)
	}
	ids := BatchAskIDs(b)
	if len(ids) != 1 || ids[0] != "a1" {
		t.Fatalf("ids = %v", ids)
	}
}

func TestBuildFeedBatchSkipsFedAnswers(t *testing.T) {
	asks := []*liveAsk{{ID: "a1", State: AskAnswered, Answer: "ans", Fed: true}}
	b := BuildFeedBatch(FeedBatchInput{Asks: asks, Fed: 0})
	if len(b.Answers) != 0 {
		t.Fatalf("fed answer must not be reselected: %+v", b.Answers)
	}
}

func TestMeetingClockFormatting(t *testing.T) {
	if meetingClock(0) != "0:00" || meetingClock(65) != "1:05" {
		t.Fatal("m:ss wrong")
	}
	if meetingClock(3661) != "1:01:01" {
		t.Fatalf("h:mm:ss = %s", meetingClock(3661))
	}
	if meetingClock(-5) != "0:00" {
		t.Fatal("negative clamps")
	}
}

func TestOneLineAndCut(t *testing.T) {
	if oneLine("a\n\t b  c") != "a b c" {
		t.Fatal("oneLine")
	}
	cut := cutRunes(strings.Repeat("x", 200), 10)
	if runeCount(cut) != 10 {
		t.Fatal("cutRunes")
	}
}

func TestInvalidFieldMapping(t *testing.T) {
	err := wrapInvalid("images")
	if InvalidField(err) != "images" {
		t.Fatalf("field = %q", InvalidField(err))
	}
}
