//go:build unix

package tuisubmit

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// brokenPrint is a claude -p that takes some lines and then closes its input.
type brokenPrint struct {
	takes  int
	broken func()
}

func (*brokenPrint) Close() error { return nil }

func (p *brokenPrint) Write(l []byte) (int, error) {
	if p.takes > 0 {
		p.takes--
		return len(l), nil
	}
	if p.broken != nil {
		p.broken()
	}
	return 0, io.ErrClosedPipe
}

// forward runs the print fallback of the launch "live" over lines, and leaves the journal to the next process.
func (f *inputFixture) forward(w io.WriteCloser, sent ...[]byte) {
	f.t.Helper()
	j, replay, _, err := PrepareBridgeInputs(f.t.Context(), f.journal, "live", time.Now())
	if err != nil || len(replay) != 0 {
		f.t.Fatal(err, replay)
	}
	defer j.Close()
	lines := make(chan []byte, len(sent))
	for _, l := range sent {
		lines <- l
	}
	close(lines)
	NewSubmitter(j, f.journal, InputPane{}).ForwardFallback(f.t.Context(), w, nil, lines)
}

func (f *inputFixture) wantHeld(id, token, launch string) {
	f.t.Helper()
	if in, ok := readAccepted(f.journal, id); !ok || in.Token != token || in.Launch != launch {
		f.t.Errorf("accepted %s: found %v, token %q, launch %q", id, ok, in.Token, in.Launch)
	}
}

// resend is line's message sent again: a new attempt with the same hub receipt.
func resend(t *testing.T, line []byte, at time.Time) []byte {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(line, &fields); err != nil {
		t.Fatal(err)
	}
	fields["uuid"], fields["sent_at"] = "second", at
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPortFallbackOrder(t *testing.T) {
	for _, step := range []time.Duration{time.Second, 0, -time.Hour} {
		t.Run(step.String(), func(t *testing.T) {
			f := newInputFixture(t)
			now := time.Now()
			a := f.timedFor("live", "A", now, time.Time{})
			b := f.timedFor("live", "B", now.Add(step), time.Time{})
			f.forward(&brokenPrint{}, a, b)
			f.wantHeld("A", "token-A", "live")
			f.want(f.recover(true), "replay A, replay B")
		})
	}
}

// The failed message is not the first one, so after a clock step its place is recorded and not only its send time.
func TestFallbackFailureAfterDelivery(t *testing.T) {
	for _, step := range []time.Duration{time.Second, -time.Hour} {
		t.Run(step.String(), func(t *testing.T) {
			f := newInputFixture(t)
			now := time.Now()
			a := f.timedFor("live", "A", now, time.Time{})
			b := f.timedFor("live", "B", now.Add(step), time.Time{})
			c := f.timedFor("live", "C", now.Add(2*step), time.Time{})
			f.forward(&brokenPrint{takes: 1}, a, b, c)
			f.wantHeld("B", "token-B", "live")
			f.want(f.recover(true), "replay B, replay C")
		})
	}
}

// A new send of the message is a new attempt: it goes after what was sent before it, also when it comes while the
// earlier attempt fails.
func TestFallbackFailureKeepsResendLast(t *testing.T) {
	for _, during := range []bool{false, true} {
		for _, hub := range []time.Time{{}, time.Now()} {
			t.Run(map[bool]string{false: "after", true: "during"}[during]+map[bool]string{false: " receipt", true: ""}[hub.IsZero()], func(t *testing.T) {
				f := newInputFixture(t)
				now := time.Now()
				a := f.timedFor("live", "A", now, hub)
				b := f.timedFor("live", "B", now.Add(time.Second), time.Time{})
				again := func() {
					if err := AcceptBridgeInput(f.journal, resend(t, a, now.Add(2*time.Second)), "live"); err != nil {
						t.Fatal(err)
					}
				}
				w := &brokenPrint{}
				if during {
					w.broken = again
				}
				f.forward(w, a, b)
				if !during {
					again()
				}
				f.wantHeld("A", "second", "live")
				f.want(f.recover(true), "replay B, replay A")
			})
		}
	}
}

func TestFallbackFailureWithBrokenCounter(t *testing.T) {
	for _, mode := range []os.FileMode{0600, 0} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newInputFixture(t)
			now := time.Now()
			a := f.timedFor("live", "A", now, time.Time{})
			b := f.timedFor("live", "B", now.Add(-time.Hour), time.Time{})
			if err := os.WriteFile(f.journal+".seq", []byte("bad"), mode); err != nil {
				t.Fatal(err)
			}
			f.forward(&brokenPrint{}, a, b)
			f.wantHeld("A", "token-A", "live")
			f.want(f.recover(true), "replay A, replay B")
		})
	}
}

// A withdrawal that could not be saved leaves the message waiting where it was.
func TestFailedWithdrawalKeepsOrder(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("live", "A", now, time.Time{})
	f.timedFor("live", "B", now.Add(time.Second), time.Time{})
	j := f.open()
	if err := os.MkdirAll(filepath.Join(f.journal, "blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	in, _ := ownedInput(a)
	if _, ok, err := j.withdraw(in); ok || err == nil {
		t.Fatalf("withdrawn %v, error %v", ok, err)
	}
	if err := os.RemoveAll(f.journal); err != nil {
		t.Fatal(err)
	}
	j.Close()
	f.wantHeld("A", "token-A", "live")
	f.want(f.recover(true), "replay A, replay B")
}

func TestFallbackResendDuringClockStep(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("live", "A", now, time.Time{})
	f.forward(&brokenPrint{broken: func() {
		if err := AcceptBridgeInput(f.journal, resend(t, a, now.Add(-time.Hour)), "next"); err != nil {
			t.Fatal(err)
		}
	}}, a)
	f.wantHeld("A", "second", "next")
}

func TestFallbackRestoresDamagedAcceptance(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	j, _, _, err := PrepareBridgeInputs(t.Context(), f.journal, "live", now)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	a := f.timedFor("live", "A", now, time.Time{})
	name := acceptedFile(f.journal, "A")
	if err := os.WriteFile(name, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	ch := make(chan []byte, 1)
	ch <- a
	close(ch)
	NewSubmitter(j, f.journal, InputPane{}).ForwardFallback(t.Context(), &brokenPrint{}, nil, ch)
	j.Close()
	got := f.recover(true)
	t.Logf("recovered=%q", got)
	f.want(got, "replay A")
	if raw, err := os.ReadFile(name + ".damaged"); err != nil || string(raw) != "{" {
		t.Fatalf("damaged record = %q, error %v", raw, err)
	}
}

// The first link found a bad file, but a resend wins before repair takes the directory lock.
func TestFallbackResendBeforeQuarantine(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("live", "A", now, time.Time{})
	name := acceptedFile(f.journal, "A")
	tmp := filepath.Join(acceptedDir(f.journal), ".input-restore")
	if err := os.Rename(name, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readAccepted(f.journal, "A"); ok {
		t.Fatal("first check unexpectedly found a valid record")
	}
	if err := AcceptBridgeInput(f.journal, resend(t, a, now.Add(-time.Hour)), "next"); err != nil {
		t.Fatal(err)
	}
	if err := repairAccepted(f.journal, "A", tmp); err != nil {
		t.Fatal(err)
	}
	f.wantHeld("A", "second", "next")
	if _, err := os.Stat(name + ".damaged"); !os.IsNotExist(err) {
		t.Fatalf("quarantined the resend: %v", err)
	}
	f.want(f.recover(true), "replay A")
}
