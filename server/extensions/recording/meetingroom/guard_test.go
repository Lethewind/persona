package meetingroom

import (
	"testing"
	"time"
)

func defaultGuardPolicy() guardPolicy {
	return guardPolicy{
		Quiet:       10 * time.Minute,
		Limit:       60 * time.Minute,
		Keep:        time.Hour,
		AutoEndWait: 10 * time.Minute,
	}
}

func TestGuardQuietAndLongDue(t *testing.T) {
	g := newMeetingGuard()
	pol := defaultGuardPolicy()
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	// No edge and wall time short -> nothing.
	res := g.Check(guardInput{CreatedAt: start}, pol, start.Add(5*time.Minute))
	if len(res.Due) != 0 {
		t.Fatalf("early due: %+v", res.Due)
	}
	// Quiet wall threshold reached -> quiet reminder with minutes.
	res = g.Check(guardInput{CreatedAt: start}, pol, start.Add(11*time.Minute))
	if len(res.Due) != 1 || res.Due[0].Reason != ReminderQuiet || res.Due[0].Minutes != 10 {
		t.Fatalf("quiet due = %+v", res.Due)
	}
	// Same reason does not re-remind.
	res = g.Check(guardInput{CreatedAt: start}, pol, start.Add(12*time.Minute))
	if len(res.Due) != 0 {
		t.Fatalf("duplicate quiet: %+v", res.Due)
	}
	// Long threshold.
	g2 := newMeetingGuard()
	res = g2.Check(guardInput{CreatedAt: start}, pol, start.Add(61*time.Minute))
	if len(res.Due) != 2 {
		t.Fatalf("both due = %+v", res.Due)
	}
	var long *reminder
	for i := range res.Due {
		if res.Due[i].Reason == ReminderLong {
			long = &res.Due[i]
		}
	}
	if long == nil || long.Minutes != 61 {
		t.Fatalf("long reminder = %+v", long)
	}
}

func TestGuardKeepSilencesAndResetsQuiet(t *testing.T) {
	g := newMeetingGuard()
	pol := defaultGuardPolicy()
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	now := start.Add(11 * time.Minute)
	g.Check(guardInput{CreatedAt: start}, pol, now)
	if !g.Keep(ReminderQuiet, now, pol.Keep, 660) {
		t.Fatal("keep should succeed while active")
	}
	// Within keep window the reason is not due even past threshold.
	res := g.Check(guardInput{CreatedAt: start, EdgeSeconds: 2000, SpeechTo: 0}, pol, now.Add(30*time.Minute))
	for _, d := range res.Due {
		if d.Reason == ReminderQuiet {
			t.Fatal("quiet silenced by keep")
		}
	}
	// After keep window it can remind again.
	res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 2000, SpeechTo: 0}, pol, now.Add(time.Hour+time.Minute))
	found := false
	for _, d := range res.Due {
		if d.Reason == ReminderQuiet {
			found = true
		}
	}
	if !found {
		t.Fatal("quiet should be due after keep window")
	}
	// Keep on stopped guard returns false.
	g.MarkStopped()
	if g.Keep(ReminderLong, now, pol.Keep, 0) {
		t.Fatal("keep after stop must be false")
	}
}

func TestGuardAutoEndAfterUnansweredQuiet(t *testing.T) {
	g := newMeetingGuard()
	pol := defaultGuardPolicy()
	pol.AutoEnd = true
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	quietAt := start.Add(11 * time.Minute)
	// Edge 1300s, last speech at 600s -> 700s quiet, past the 600s threshold.
	res := g.Check(guardInput{CreatedAt: start, EdgeSeconds: 1300, SpeechTo: 600, SpeechSeq: 3}, pol, quietAt)
	if len(res.Due) != 1 {
		t.Fatalf("quiet due = %+v", res.Due)
	}
	// 9 minutes later, speech unchanged -> no auto end yet.
	res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 1800, SpeechTo: 600, SpeechSeq: 3}, pol, quietAt.Add(9*time.Minute))
	if res.AutoEnd {
		t.Fatal("auto end before guardAutoEnd")
	}
	// 10 minutes later and no new speech -> auto end.
	res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 1900, SpeechTo: 600, SpeechSeq: 3}, pol, quietAt.Add(10*time.Minute))
	if !res.AutoEnd {
		t.Fatal("auto end should fire after 10m unanswered")
	}
	// New speech moves the snapshot condition: SpeechTo advanced -> no end.
	g2 := newMeetingGuard()
	g2.Check(guardInput{CreatedAt: start, EdgeSeconds: 1300, SpeechTo: 600, SpeechSeq: 3}, pol, quietAt)
	res = g2.Check(guardInput{CreatedAt: start, EdgeSeconds: 1900, SpeechTo: 900, SpeechSeq: 4}, pol, quietAt.Add(10*time.Minute))
	if res.AutoEnd {
		t.Fatal("new speech must prevent auto end")
	}
	// Bot recordings auto-end even without owner policy flag.
	pol2 := pol
	pol2.AutoEnd = false
	g3 := newMeetingGuard()
	g3.Check(guardInput{CreatedAt: start, EdgeSeconds: 1300, SpeechTo: 600, SpeechSeq: 3, Bot: true}, pol2, quietAt)
	res = g3.Check(guardInput{CreatedAt: start, EdgeSeconds: 1900, SpeechTo: 600, SpeechSeq: 3, Bot: true}, pol2, quietAt.Add(10*time.Minute))
	if !res.AutoEnd {
		t.Fatal("bot meeting should auto-end by default")
	}
}

func TestGuardDisabledWhenBothZero(t *testing.T) {
	g := newMeetingGuard()
	res := g.Check(guardInput{}, guardPolicy{}, time.Now())
	if len(res.Due) != 0 || res.AutoEnd {
		t.Fatalf("disabled policy produced %+v", res)
	}
}

func TestReminderKeyAndID(t *testing.T) {
	if got := ReminderKey("rec", "quiet"); got != "meeting-reminder:rec:quiet" {
		t.Fatalf("key = %q", got)
	}
	id := ReminderNotificationID("long", "rec", 123)
	if id != "ntf_meeting_long_rec_123" {
		t.Fatalf("id = %q", id)
	}
}

func TestGuardConcurrentChecksRace(t *testing.T) {
	g := newMeetingGuard()
	pol := defaultGuardPolicy()
	start := time.Now()
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				now := start.Add(time.Duration((i*50+j)%120) * time.Minute)
				_ = g.Check(guardInput{CreatedAt: start, EdgeSeconds: float64(j * 60)}, pol, now)
				_ = g.Keep(ReminderQuiet, now, pol.Keep, float64(j))
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
