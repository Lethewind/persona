package meetingroom

import (
	"errors"
	"testing"
	"time"
)

func TestParseAskValidation(t *testing.T) {
	valid := AskRequest{ID: "22222222-2222-4222-8222-222222222222", Question: "  what is next? "}
	a, err := ParseAsk(valid)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "22222222-2222-4222-8222-222222222222" || a.Question != "what is next?" {
		t.Fatalf("parsed = %+v", a)
	}
	if a.State != AskPending || a.Source != AskTyped {
		t.Fatalf("state/source = %s %s", a.State, a.Source)
	}
	if _, err := ParseAsk(AskRequest{ID: "not-uuid", Question: "x"}); err == nil {
		t.Fatal("bad id must fail")
	}
	long := string(make([]rune, maxAskQuestionRunes+1))
	for i := range long {
		long = long[:i] + "q" + long[i+1:]
	}
	if _, err := ParseAsk(AskRequest{ID: "33333333-3333-4333-8333-333333333333", Question: long}); err == nil {
		t.Fatal("overlong question must fail")
	}
	// Captions source.
	c, err := ParseAsk(AskRequest{ID: "44444444-4444-4444-8444-444444444444", Captions: true, At: floatPtr(12.5)})
	if err != nil || c.Source != AskHeard || !c.Captions {
		t.Fatalf("caption ask = %+v err=%v", c, err)
	}
	// Spoken without text stays typed.
	s, err := ParseAsk(AskRequest{ID: "55555555-5555-4555-8555-555555555555", Spoken: true})
	if err != nil || s.Spoken || s.Source != AskTyped {
		t.Fatalf("empty spoken = %+v", s)
	}
}

func floatPtr(f float64) *float64 { return &f }

func TestAskStartIDempotencyAndShape(t *testing.T) {
	b := newAskBook()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	id := "66666666-6666-4666-8666-666666666666"
	a1, _ := ParseAsk(AskRequest{ID: id, Question: "Same question"})
	got, ch, _, err := b.start(a1, now)
	if err != nil || got != a1 || ch == nil {
		t.Fatalf("start1 got=%v ch=%v err=%v", got, ch, err)
	}
	// Same id+shape returns the running channel.
	a2, _ := ParseAsk(AskRequest{ID: id, Question: "Same question"})
	got2, ch2, _, err := b.start(a2, now.Add(time.Second))
	if err != nil || got2 != a1 || ch2 != ch {
		t.Fatalf("replay should return running channel: %v %v %v", got2, ch2, err)
	}
	// Same id different question -> op id reused.
	a3, _ := ParseAsk(AskRequest{ID: id, Question: "Different"})
	if _, _, _, err := b.start(a3, now.Add(2*time.Second)); err != ErrOpIDReused {
		t.Fatalf("shape mismatch err = %v want ErrOpIDReused", err)
	}
	b.finish(id, ch)
	// After finish, same id returns stored ask with nil channel.
	a4, _ := ParseAsk(AskRequest{ID: id, Question: "Same question"})
	got4, ch4, _, err := b.start(a4, now.Add(3*time.Second))
	if err != nil || got4 != a1 || ch4 != nil {
		t.Fatalf("post-finish = %v %v %v", got4, ch4, err)
	}
}

func TestAskCapacityAndBusy(t *testing.T) {
	b := newAskBook()
	now := time.Now()
	// Two running runners under one id are allowed; a third is rejected.
	id := "77777777-7777-4777-8777-777777777777"
	ch1 := make(chan struct{})
	ch2 := make(chan struct{})
	b.running[makeAskRunKey("", id)] = map[chan struct{}]struct{}{ch1: {}, ch2: {}}
	if b.runningCount(id) != 2 {
		t.Fatal("running count")
	}

	// Capacity cap at 100 kept asks. Settling each answer keeps the separate
	// two-in-flight gate from stopping the fill at the third question.
	b2 := newAskBook()
	for i := 0; i < maxAsks; i++ {
		ax, _ := ParseAsk(AskRequest{ID: uuidFor(i), Question: "q" + itoa(i)})
		_, ch, _, err := b2.start(ax, now)
		if err != nil {
			t.Fatalf("ask %d: %v", i, err)
		}
		if ch != nil {
			b2.finish(ax.ID, ch)
		}
	}
	extra, _ := ParseAsk(AskRequest{ID: "99999999-9999-4999-8999-999999999999", Question: "overflow"})
	if _, _, _, err := b2.start(extra, now); err != ErrAsksFull {
		t.Fatalf("cap err = %v want ErrAsksFull", err)
	}
}

// uuidFor builds a valid deterministic UUID from an index.
func uuidFor(i int) string {
	const hex = "0123456789abcdef"
	var b [36]byte
	for j := range b {
		b[j] = '0'
	}
	// Fill the 12 hex chars of the last group with the index digits pattern.
	suffix := ""
	n := i
	for k := 0; k < 12; k++ {
		suffix = string(hex[n%16]) + suffix
		n /= 16
	}
	return "00000000-0000-4000-8000-" + suffix
}

func TestAskDedupCooldown(t *testing.T) {
	b := newAskBook()
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	id1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	a1, _ := ParseAsk(AskRequest{ID: id1, Question: "  What   did we decide? "})
	got, _, _, err := b.start(a1, now)
	if err != nil || got != a1 {
		t.Fatalf("first = %v %v", got, err)
	}
	// Identical normalized question within cooldown, different client id:
	// dedup returns the latest ask rather than starting a duplicate.
	id2 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	a2, _ := ParseAsk(AskRequest{ID: id2, Question: "what did we decide?"})
	got2, _, _, err := b.start(a2, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got2 != a1 {
		t.Fatalf("cooldown should reuse latest ask, got %+v want %+v", got2, a1)
	}
	// After the window a new ask starts.
	a3, _ := ParseAsk(AskRequest{ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Question: "what did we decide?"})
	got3, _, _, err := b.start(a3, now.Add(AskDedupWindow+time.Second))
	if err != nil || got3 != a3 {
		t.Fatalf("after window should start new: %v %v", got3, err)
	}
}

func TestAskAnswerAndFailGuards(t *testing.T) {
	b := newAskBook()
	now := time.Now()
	a, _ := ParseAsk(AskRequest{ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Question: "q"})
	_, ch, _, _ := b.start(a, now)
	if !b.answer(a.ID, "answer", nil, now) {
		t.Fatal("answer should settle pending")
	}
	if b.answer(a.ID, "again", nil, now) {
		t.Fatal("second answer must not write")
	}
	if a.State != AskAnswered || a.Answer != "answer" {
		t.Fatalf("state = %s %q", a.State, a.Answer)
	}
	b.finish(a.ID, ch)

	a2, _ := ParseAsk(AskRequest{ID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Question: "q2"})
	b.start(a2, now)
	if !b.fail(a2.ID, AskErrorModelTimeout) {
		t.Fatal("fail should settle")
	}
	if a2.State != AskFailed || a2.Error != AskErrorModelTimeout {
		t.Fatalf("fail state = %s %s", a2.State, a2.Error)
	}
}

func TestAskLimitsAreScopedByRecording(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	b := newAskBook()
	start := func(recordingID, id, question string) (chan struct{}, error) {
		a, err := ParseAsk(AskRequest{ID: id, RecordingID: recordingID, Question: question})
		if err != nil {
			t.Fatal(err)
		}
		_, ch, _, err := b.start(a, now)
		return ch, err
	}

	ch1, err := start("rec-a", "aaaaaaaa-0000-4000-8000-000000000001", "first")
	if err != nil || ch1 == nil {
		t.Fatalf("first: ch=%v err=%v", ch1, err)
	}
	ch2, err := start("rec-a", "aaaaaaaa-0000-4000-8000-000000000002", "second")
	if err != nil || ch2 == nil {
		t.Fatalf("second: ch=%v err=%v", ch2, err)
	}
	if _, err := start("rec-a", "aaaaaaaa-0000-4000-8000-000000000003", "third"); !errors.Is(err, ErrAskBusy) {
		t.Fatalf("third same recording err = %v, want ErrAskBusy", err)
	}
	other, err := start("rec-b", "bbbbbbbb-0000-4000-8000-000000000001", "other meeting")
	if err != nil || other == nil {
		t.Fatalf("other recording must have its own concurrency budget: ch=%v err=%v", other, err)
	}

	b.finish("aaaaaaaa-0000-4000-8000-000000000001", ch1)
	ch3, err := start("rec-a", "aaaaaaaa-0000-4000-8000-000000000003", "third")
	if err != nil || ch3 == nil {
		t.Fatalf("after one answer finished: ch=%v err=%v", ch3, err)
	}
	b.finish("aaaaaaaa-0000-4000-8000-000000000002", ch2)
	b.finish("aaaaaaaa-0000-4000-8000-000000000003", ch3)
	b.finish("bbbbbbbb-0000-4000-8000-000000000001", other)

	// The 100-question ceiling is also per recording.
	full := newAskBook()
	for i := 0; i < maxAsks; i++ {
		id := uuidFor(i)
		a, _ := ParseAsk(AskRequest{ID: id, RecordingID: "rec-full", Question: "q" + itoa(i)})
		_, ch, _, err := full.start(a, now)
		if err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
		full.finish(id, ch)
	}
	extra, _ := ParseAsk(AskRequest{ID: "99999999-9999-4999-8999-999999999999", RecordingID: "rec-full", Question: "overflow"})
	if _, _, _, err := full.start(extra, now); !errors.Is(err, ErrAsksFull) {
		t.Fatalf("full recording err = %v, want ErrAsksFull", err)
	}
	otherRecording, _ := ParseAsk(AskRequest{ID: "99999999-9999-4999-8999-999999999998", RecordingID: "rec-space", Question: "elsewhere"})
	if _, _, created, err := full.start(otherRecording, now); err != nil || !created {
		t.Fatalf("another recording must keep its own 100-ask budget: created=%v err=%v", created, err)
	}
}
