//go:build unix

package tuisubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// report sends the hub what it does not have yet, as the node does, and returns it.
func (f *inputFixture) report() (sent []string) {
	f.t.Helper()
	if _, err := FlushInputReports(f.t.Context(), f.journal, func(_ context.Context, proof devicewire.ModelInputReport) error {
		sent = append(sent, string(proof.State)+" "+string(proof.ClientMsgID))
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return sent
}

func (f *inputFixture) reports(want ...string) {
	f.t.Helper()
	if got := f.report(); !slices.Equal(got, want) {
		f.t.Fatalf("the hub got %q, want %q", got, want)
	}
}

func (f *inputFixture) row(v map[string]any) []byte {
	f.t.Helper()
	raw, _ := json.Marshal(v)
	raw = append(raw, '\n')
	file, err := os.OpenFile(f.session, os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = file.Write(raw)
		_ = file.Close()
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

// resend is the owner sending message id again under the same delivery ID, which the node gives a reference of its own.
func (f *inputFixture) resend(id, token string) []byte {
	f.t.Helper()
	line := f.line(id, token)
	if err := AcceptInput(f.journal, line); err != nil {
		f.t.Fatal(err)
	}
	return line
}

func withContent(line []byte) []byte {
	var m map[string]any
	_ = json.Unmarshal(line, &m)
	m["type"], m["message"] = "user", map[string]any{"content": "words"}
	raw, _ := json.Marshal(m)
	return raw
}

func (f *inputFixture) stop() {
	f.t.Helper()
	if err := StopInputs(f.journal, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *inputFixture) takeBack(id string) {
	f.row(map[string]any{"type": "queue-operation", "operation": "remove", "content": tuiDeliveryMarker("token-" + id)})
}

// cancelled leaves message "one" typed and then stopped or taken back, settled before Claude Code wrote anything of it.
func cancelled(t *testing.T, how string, reported bool) *inputFixture {
	f := newInputFixture(t)
	f.queue(f.accept("one"), false)
	if how == "stop" {
		f.stop()
	} else {
		f.takeBack("one")
	}
	f.want(f.recover(how == "removal"), "cancelled one")
	if reported {
		f.reports("cancelled one")
		f.want(f.recover(true), "") // the hub has it, and the journal was cleaned
	}
	return f
}

func TestTUILateReadWinsOverCancelled(t *testing.T) {
	for _, how := range []string{"stop", "removal"} {
		for _, reported := range []bool{false, true} {
			for _, seen := range []string{"by the running process", "by the process that starts", "after a restart"} {
				name := how + ", read seen " + seen
				if reported {
					name += ", hub has the cancellation"
				}
				t.Run(name, func(t *testing.T) {
					f := cancelled(t, how, reported)
					var got []devicewire.ModelInputReport
					switch seen {
					case "by the running process":
						j := f.open()
						got = j.Observe(f.row(map[string]any{"type": "user", "uuid": "read-one", "message": map[string]any{"content": tuiDeliveryMarker("token-one")}}))
						_ = j.Close()
					case "by the process that starts":
						f.read("one")
						j := f.open()
						got = j.Reinspect()
						_ = j.Close()
					case "after a restart":
						f.read("one")
						f.want(f.recover(true), "read one") // and nothing is typed again
					}
					if seen != "after a restart" && (len(got) != 1 || got[0].State != tuiInputRead || got[0].ModelLine != "read-one") {
						t.Fatalf("the late read: %v", got)
					}
					f.reports("read one")
					f.stop() // a read stays a read
					f.want(f.recover(true), "")
					f.reports()
				})
			}
		}
	}
}

func TestTUIReadStaysReadAfterStop(t *testing.T) {
	f := newInputFixture(t)
	f.queue(f.accept("one"), false)
	f.read("one")
	f.want(f.recover(true), "read one")
	f.stop()
	f.takeBack("one")
	f.want(f.recover(true), "read one")
	f.reports("read one")
}

func TestTUICancelledUnreadIsNotSentAgain(t *testing.T) {
	for _, how := range []string{"stop", "removal"} {
		t.Run(how, func(t *testing.T) {
			f := cancelled(t, how, true)
			for range 3 { // restarts
				f.want(f.recover(true), "")
				f.reports()
			}
			j := f.open()
			if got := j.Reinspect(); len(got) != 0 {
				t.Fatalf("an unread message changed: %v", got)
			}
			original := j.inputs[0]
			line, _ := json.Marshal(map[string]any{"client_msg_id": "one", "uuid": "token-one", "sent_at": original.Sent})
			for _, retry := range []bool{true, false} {
				if _, send, _ := j.StageLine(line, f.session, CaptureInputPane(41), retry); send {
					t.Fatalf("the cancelled message went in again (replay %v)", retry)
				}
			}
			_ = j.Close()
			f.row(map[string]any{"type": "user", "uuid": "other", "message": map[string]any{"content": "another message"}})
			f.want(f.recover(true), "")
		})
	}
}

// A cancelled message waits a day for its late read. One never typed has none to wait for.
func TestTUICancelledIsKeptForADay(t *testing.T) {
	path := newInputFixture(t).journal
	entry := func(id string, status tuiInputStatus, age time.Duration, waiting bool) tuiPendingInput {
		return tuiPendingInput{ID: id, Token: id, Status: status, Sent: time.Now().Add(-age), Waiting: waiting}
	}
	inputs := []tuiPendingInput{
		entry("recent", tuiInputCancelled, 23*time.Hour, false),
		entry("old", tuiInputCancelled, 25*time.Hour, false),
		entry("never typed", tuiInputCancelled, 0, true),
		entry("read", tuiInputRead, 0, false),
	}
	writeReportFixture(t, path, inputs)
	acks, _ := json.Marshal(inputReports(inputs))
	writeInputFixture(t, path+".acks", acks)
	j, err := OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, _, err := j.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(j.inputs) != 1 || j.inputs[0].ID != "recent" {
		t.Fatalf("kept %v", inputReports(j.inputs))
	}
}

// Keeping the entry must not swallow what the owner sends again under the same delivery ID, or lose the earlier read
// when that one is stopped too.
func TestTUIOwnerResendAfterCancelled(t *testing.T) {
	again := func(f *inputFixture) []byte { return f.resend("one", "token-again") }
	t.Run("typed", func(t *testing.T) {
		f := cancelled(t, "stop", true)
		f.queue(again(f), false)
	})
	t.Run("the process ended before typing it", func(t *testing.T) {
		f := cancelled(t, "stop", true)
		line := again(f)
		f.want(f.recover(true), "replay one")
		f.queue(line, true)
	})
	t.Run("the same after an unconfirmed one", inBubble(func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("one"), false)
		f.want(f.recover(false), "unconfirmed one")
		f.reports("unconfirmed one")
		line := again(f)
		f.want(f.recover(true), "replay one")
		f.queue(line, true)
	}))
	for _, typed := range []bool{true, false} {
		t.Run("stopped as well", func(t *testing.T) {
			f := cancelled(t, "removal", true)
			line := again(f)
			f.stop()
			if typed {
				j := f.open()
				if _, send, err := j.StageLine(line, f.session, CaptureInputPane(41), false); send || err == nil {
					t.Fatalf("a stopped message went in: %v, %v", send, err)
				}
				_ = j.Close()
			}
			f.want(f.recover(true), "")
			f.read("one")
			f.want(f.recover(true), "read one")
		})
	}
}

// The owner was told that a new send did not go in and may send the words again, so that attempt never goes in later.
// The attempt before it, typed under the same delivery ID, can still turn out read.
func TestTUIAbandonedResendIsNotReplayed(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		prior         func(*testing.T) *inputFixture
	}{
		{"after a cancelled attempt", "unconfirmed one", func(t *testing.T) *inputFixture { return cancelled(t, "stop", true) }},
		{"after a cancellation the hub does not have", "unconfirmed one", func(t *testing.T) *inputFixture { return cancelled(t, "stop", false) }},
		{"after an unconfirmed attempt", "", func(t *testing.T) *inputFixture {
			f := newInputFixture(t)
			f.queue(f.accept("one"), false)
			f.want(f.recover(false), "unconfirmed one")
			f.reports("unconfirmed one")
			return f
		}},
		{"after a read", "read one", func(t *testing.T) *inputFixture {
			f := newInputFixture(t)
			f.queue(f.accept("one"), false)
			f.read("one")
			f.want(f.recover(true), "read one")
			return f
		}},
	} {
		t.Run(tc.name, inBubble(func(t *testing.T) {
			f := tc.prior(t)
			<-time.After(time.Millisecond) // the bubble's clock: what is sent now is later than the stop
			ahead, again := f.accept("ahead"), f.resend("one", "token-again")
			waiting := make(chan []byte, 1)
			waiting <- withContent(again)
			j, told := f.open(), 0
			s := NewSubmitter(j, f.journal, CaptureInputPane(41)).
				Typing(t.TempDir(), func(context.Context, string) error { return errors.New("the paste failed") }, func() string { return f.session }).
				Telling(io.Discard, func([]devicewire.ModelInputReport) {}, func(_ error, count int) { told = count })
			if s.answer(t.Context(), s.Submit(t.Context(), withContent(ahead), 1, false), [][]byte{withContent(ahead)}, waiting) || told != 2 {
				t.Fatalf("told the owner about %d messages, want 2", told)
			}
			_ = j.Close()
			want := []string{"unconfirmed ahead"}
			if tc.outcome != "" {
				want = append([]string{tc.outcome}, want...)
			}
			f.reports(want...)
			for range 2 { // restarts
				f.want(f.recover(true), "")
			}
			j = f.open()
			if _, send, _ := j.StageLine(again, f.session, CaptureInputPane(41), true); send {
				t.Fatal("the attempt the owner was told about went in")
			}
			_ = j.Close()
			if tc.outcome != "read one" {
				f.read("one")
				f.want(f.recover(true), "read one")
				f.reports("read one")
			}
			if files, _ := os.ReadDir(acceptedDir(f.journal)); len(files) != 0 {
				t.Fatalf("still accepted: %v", files)
			}
		}))
	}
}

func TestTUIEarlierAttemptTurnsOutRead(t *testing.T) {
	again := func(t *testing.T, tokens ...string) *inputFixture {
		f := cancelled(t, "stop", true)
		for _, token := range tokens {
			f.queue(f.resend("one", token), false)
		}
		return f
	}
	t.Run("after a restart", func(t *testing.T) {
		f := again(t, "token-second")
		f.read("one")
		f.want(f.recover(true), "read one") // and the second attempt is not replayed
		f.reports("read one")
	})
	t.Run("by the running process", func(t *testing.T) {
		f := again(t, "token-second")
		j := f.open()
		defer j.Close()
		row := f.row(map[string]any{"type": "user", "uuid": "read-one", "message": map[string]any{"content": tuiDeliveryMarker("token-one")}})
		if got := j.Observe(row); len(got) != 1 || got[0].State != tuiInputRead || got[0].ModelLine != "read-one" {
			t.Fatalf("the earlier attempt's read: %v", got)
		}
	})
	t.Run("the replay keeps it", func(t *testing.T) {
		f := again(t)
		second := f.resend("one", "token-second")
		f.queue(second, false)
		f.want(f.recover(true), "replay one")
		f.queue(second, true)
		f.read("one")
		f.want(f.recover(true), "read one")
	})
	t.Run("not read, the second attempt is replayed", func(t *testing.T) {
		f := again(t, "token-second")
		f.want(f.recover(true), "replay one")
	})
	t.Run("a few attempts are kept", func(t *testing.T) {
		f := again(t)
		for _, token := range []string{"a", "b", "c", "d", "e", "f"} {
			f.queue(f.resend("one", token), false)
			f.stop()
			f.recover(true)
			f.report()
		}
		j := f.open()
		defer j.Close()
		if got := len(j.inputs[0].Earlier); len(j.inputs) != 1 || got != earlierKeep {
			t.Fatalf("%d entries, %d earlier attempts, want 1 and %d", len(j.inputs), got, earlierKeep)
		}
	})
}

// Message B waits while message A was sent before it and again after it. Only a send of A that was read, and is newer
// than B, keeps B from going in.
func TestTUIOrderGoesByTheSendThatWasRead(t *testing.T) {
	first := func(f *inputFixture, id string) { f.read(id) }
	again := func(f *inputFixture, id string) {
		f.row(map[string]any{"type": "user", "uuid": "read-again", "message": map[string]any{"content": tuiDeliveryMarker("token-again")}})
	}
	for _, tc := range []struct {
		name string
		read []func(*inputFixture, string)
		want string
	}{
		{"the first send of A was read", []func(*inputFixture, string){first}, "replay B, read A"},
		{"the second send of A was read", []func(*inputFixture, string){again}, "read A, unconfirmed B"},
		{"both were read", []func(*inputFixture, string){first, again}, "read A, unconfirmed B"},
		{"neither was read", nil, "replay B, replay A"},
	} {
		for _, typed := range []bool{true, false} {
			for _, seen := range []string{"at recovery", "by the running process"} {
				if !typed && tc.want != "replay B, read A" || seen != "at recovery" && len(tc.read) == 0 {
					continue
				}
				name := tc.name + ", seen " + seen
				if !typed {
					name += ", B accepted only"
				}
				t.Run(name, func(t *testing.T) {
					f := newInputFixture(t)
					f.queue(f.accept("A"), false)
					f.stop()
					f.want(f.recover(true), "cancelled A")
					f.reports("cancelled A")
					b := f.accept("B")
					if typed {
						f.queue(b, false)
					}
					f.queue(f.resend("A", "token-again"), false)
					before, err := os.ReadFile(f.session)
					if err != nil {
						t.Fatal(err)
					}
					for _, read := range tc.read {
						read(f, "A")
					}
					if seen == "by the running process" {
						rows, err := os.ReadFile(f.session)
						if err != nil {
							t.Fatal(err)
						}
						j := f.open()
						for line := range bytes.Lines(rows[len(before):]) {
							j.Observe(line)
						}
						_ = j.Close()
					}
					f.want(f.recover(true), tc.want)
				})
			}
		}
	}
}

// The transcript that would say which send was read is gone: nothing goes in that might be older.
func TestTUIOrderIsKeptWhenTheReadSendIsUnknown(t *testing.T) {
	f := newInputFixture(t)
	f.queue(f.accept("A"), false)
	f.stop()
	f.want(f.recover(true), "cancelled A")
	f.reports("cancelled A")
	f.accept("B")
	f.queue(f.resend("A", "token-again"), false)
	row := f.row(map[string]any{"type": "user", "uuid": "read-A", "message": map[string]any{"content": tuiDeliveryMarker("token-A")}})
	j := f.open()
	j.Observe(row)
	_ = j.Close()
	if err := os.Remove(f.session); err != nil {
		t.Fatal(err)
	}
	f.want(f.recover(true), "read A, unconfirmed B")
}

// The first send of A was read, B was sent after it, and A was sent again after B. When the second send cannot be
// checked, it may have been read as well, so B does not go in after it.
func TestTUIOrderIsKeptWhenANewerSendCannotBeChecked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*tuiPendingInput)
		want  string
	}{
		{"its transcript is gone", func(in *tuiPendingInput) { in.Path += ".gone" }, "read A, unconfirmed B"},
		{"it has no place in the transcript", func(in *tuiPendingInput) { in.Offset = -1 }, "read A, unconfirmed B"},
		{"its place in the transcript changed", func(in *tuiPendingInput) { in.Anchor[0]++ }, "read A, unconfirmed B"},
		{"it can be checked and was not read", func(*tuiPendingInput) {}, "replay B, read A"},
		{"it was never typed", func(in *tuiPendingInput) {
			in.Path, in.Offset, in.Anchor, in.PanePID = "", 0, [32]byte{}, 0
			in.Waiting, in.Status, in.Line = true, tuiInputUnconfirmed, nil
		}, "replay B, read A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInputFixture(t)
			f.queue(f.accept("A"), false)
			f.stop()
			f.want(f.recover(true), "cancelled A")
			f.reports("cancelled A")
			f.queue(f.accept("B"), false)
			f.queue(f.resend("A", "token-again"), false)
			f.read("A")
			inputs, err := readTUIInputs(f.journal)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(inputs, func(in tuiPendingInput) bool { return in.ID == "A" })
			if len(inputs[i].Earlier) != 1 {
				t.Fatalf("earlier sends of A: %v", inputs[i].Earlier)
			}
			tc.spoil(&inputs[i])
			writeReportFixture(t, f.journal, inputs)
			f.want(f.recover(true), tc.want)
		})
	}
}

func TestRecoveryReadCutoffAfterClockStep(t *testing.T) {
	for _, mode := range []string{"waiting", "queued", "after restart", "older waiting"} {
		t.Run(mode, func(t *testing.T) {
			f := newInputFixture(t)
			now := time.Now()
			if mode == "older waiting" {
				f.timed("B", now.Add(time.Hour), time.Time{})
				f.queue(f.timed("A", now, time.Time{}), false)
				f.read("A")
				f.want(f.recover(true), "read A, unconfirmed B")
				return
			}
			f.queue(f.timed("A", now.Add(time.Hour), time.Time{}), false)
			f.read("A")
			var launch string
			if mode == "after restart" {
				f.want(f.recover(true), "read A")
				launch = "replacement"
			}
			b := f.timedFor(launch, "B", now, time.Time{})
			if mode == "queued" {
				f.queue(b, false)
			}
			f.want(f.recover(true), "replay B, read A")
		})
	}
}
