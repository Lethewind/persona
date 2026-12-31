//go:build unix

package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type inputFixture struct {
	t                *testing.T
	journal, session string
}

func newInputFixture(t *testing.T) *inputFixture {
	dir := t.TempDir()
	f := &inputFixture{t, filepath.Join(dir, "inputs.json"), filepath.Join(dir, "session.jsonl")}
	writeInputFixture(t, f.session, []byte(`{"type":"user","uuid":"running","message":{"content":"running"}}`+"\n"))
	return f
}

func (f *inputFixture) line(id, token string) []byte {
	raw, _ := json.Marshal(map[string]any{"client_msg_id": id, "uuid": token, "sent_at": time.Now()})
	return raw
}

func (f *inputFixture) accept(id string) []byte {
	f.t.Helper()
	line := f.line(id, "token-"+id)
	if err := AcceptInput(f.journal, line); err != nil {
		f.t.Fatal(err)
	}
	return line
}

func (f *inputFixture) open() *InputJournal {
	f.t.Helper()
	j, err := OpenInputJournal(f.journal)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = j.Close() })
	return j
}

// queue types line as a bridge does, into a process whose queue takes it.
func (f *inputFixture) queue(line []byte, retry bool) {
	f.t.Helper()
	j := f.open()
	defer j.Close()
	marker, send, err := j.StageLine(line, f.session, CaptureInputPane(41), retry)
	if err != nil || !send {
		f.t.Fatalf("stage: %v, %v", send, err)
	}
	addInputQueueRow(f.t, f.session, marker)
}

func (f *inputFixture) read(id string) {
	f.t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": "read-" + id, "message": map[string]any{"content": tuiDeliveryMarker("token-" + id)}})
	file, err := os.OpenFile(f.session, os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = file.Write(append(raw, '\n'))
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// recover lists the replays and then the outcomes the hub does not have, as a bridge that starts now sees them.
func (f *inputFixture) recover(gone bool) string {
	f.t.Helper()
	j := f.open()
	defer j.Close()
	retry, outcomes, err := j.recover(f.t.Context(), func(InputPane) bool { return gone })
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, in := range retry {
		out = append(out, "replay "+in.ID)
	}
	for _, in := range outcomes {
		out = append(out, string(in.Status)+" "+in.ID)
	}
	return strings.Join(out, ", ")
}

func (f *inputFixture) want(got, want string) {
	f.t.Helper()
	if got != want {
		f.t.Fatalf("got %q, want %q", got, want)
	}
}

// inBubble runs a subtest on fake time, which passes the waits for a pane or a journal lock that stays.
func inBubble(fn func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) { synctest.Test(t, fn) }
}

func TestTUIAcceptedInputOutlivesTheProcess(t *testing.T) {
	f := newInputFixture(t)
	f.queue(f.accept("typed"), false)
	waiting := f.accept("waiting")
	f.want(f.recover(true), "replay typed, replay waiting")
	f.want(f.recover(true), "replay typed, replay waiting") // looking changes nothing
	// Typing the one that waited is its first try, so its one replay is still there.
	f.queue(waiting, true)
	f.want(f.recover(true), "replay typed, replay waiting")
	f.queue(waiting, true)
	f.want(f.recover(true), "replay typed, unconfirmed waiting")
	if files, _ := os.ReadDir(acceptedDir(f.journal)); len(files) != 0 {
		t.Fatalf("typed messages are still accepted: %v", files)
	}
}

func TestTUIAcceptedInputGoesInOnce(t *testing.T) {
	f := newInputFixture(t)
	line := f.accept("one")
	j := f.open()
	replay, _, err := j.Recover(t.Context())
	if err != nil || len(replay) != 1 {
		t.Fatalf("replay %d, error %v", len(replay), err)
	}
	if kept := SentBefore(slices.Clone(replay), time.Now().Add(-time.Hour)); len(kept) != 0 {
		t.Fatal("a message for this process counts as one an earlier process left")
	}
	for i, retry := range []bool{true, false} { // the replay, and the same line on stdin
		if _, send, err := j.StageLine(line, f.session, CaptureInputPane(41), retry); send != (i == 0) || err != nil {
			t.Fatalf("copy %d: send %v, error %v", i, send, err)
		}
	}
	// Given up on, then sent again by the owner under the same delivery ID.
	if _, err := j.Settle([][]byte{line}); err != nil {
		t.Fatal(err)
	}
	if _, send, err := j.StageLine(line, f.session, CaptureInputPane(41), false); send || err != nil {
		t.Fatalf("the settled line went in: %v, %v", send, err)
	}
	if _, send, err := j.StageLine(f.line("one", "another"), f.session, CaptureInputPane(41), false); !send || err != nil {
		t.Fatalf("the owner's resend was dropped: %v, %v", send, err)
	}
}

func TestTUIUnsettledPaneLeavesWaitingInputUnconfirmed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("typed"), false)
		waiting := f.accept("waiting")
		f.want(f.recover(false), "unconfirmed typed, unconfirmed waiting")
		// It was never typed, so the process that has it on stdin may still take it.
		f.queue(waiting, false)
	})
}

func TestTUIStopKeepsItsTime(t *testing.T) {
	f := newInputFixture(t)
	f.queue(f.accept("before"), false)
	f.accept("waiting")
	stopped := time.Now()
	after := f.accept("after")
	for _, at := range []time.Time{stopped, stopped.Add(-time.Minute)} { // the stop, and an older one recorded late
		if err := StopInputs(f.journal, at); err != nil {
			t.Fatal(err)
		}
	}
	f.want(f.recover(true), "replay after, cancelled before, cancelled waiting")
	f.queue(after, true)
	j := f.open()
	late, _ := json.Marshal(map[string]any{"client_msg_id": "late", "uuid": "token-late", "sent_at": stopped.Add(-time.Second)})
	if _, send, err := j.StageLine(late, f.session, CaptureInputPane(41), false); send || !errors.Is(err, ErrInputStopped) {
		t.Fatalf("a message from before the stop: send %v, error %v", send, err)
	}
	reports := inputReports(j.inputs)
	if i := slices.IndexFunc(reports, func(r devicewire.ModelInputReport) bool { return r.ClientMsgID == "late" }); i < 0 || reports[i].State != tuiInputCancelled {
		t.Fatalf("no outcome for it: %v", reports)
	}
}

func TestTUIReadWinsOverStopAndUnconfirmed(t *testing.T) {
	t.Run("read before the stop", func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("one"), false)
		f.read("one")
		if err := StopInputs(f.journal, time.Now()); err != nil {
			t.Fatal(err)
		}
		f.want(f.recover(true), "read one")
	})
	t.Run("read by the old process after it was settled", inBubble(func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("one"), false)
		f.want(f.recover(false), "unconfirmed one")
		if _, err := FlushInputReports(t.Context(), f.journal, func(context.Context, devicewire.ModelInputReport) error { return nil }); err != nil {
			t.Fatal(err)
		}
		f.want(f.recover(true), "") // the hub has it
		f.read("one")
		j := f.open()
		if got := j.Reinspect(); len(got) != 1 || got[0].State != tuiInputRead {
			t.Fatalf("the process that starts now does not see the read: %v", got)
		}
		_ = j.Close()
		f.want(f.recover(true), "read one")
	}))
}

func TestTUIOlderInputsDoNotFollowNewerOnes(t *testing.T) {
	t.Run("a newer one was read", func(t *testing.T) {
		f := newInputFixture(t)
		f.accept("older")
		f.queue(f.accept("newer"), false)
		f.read("newer")
		f.want(f.recover(true), "read newer, unconfirmed older")
	})
	t.Run("a process started without the journal", inBubble(func(t *testing.T) {
		f := newInputFixture(t)
		f.queue(f.accept("typed"), false)
		f.accept("waiting")
		held := f.open()
		if j, _, _, err := PrepareInputJournal(t.Context(), f.journal); err == nil {
			_ = j.Close()
			t.Fatal("the journal was not locked")
		}
		_ = held.Close()
		f.accept("newer")
		f.want(f.recover(true), "replay newer, unconfirmed typed, unconfirmed waiting")
	}))
}

func TestReadInputMarkWhitespaceAndParseError(t *testing.T) {
	dir := t.TempDir()

	trimmedPath := filepath.Join(dir, "mark-newline")
	wantNS := int64(1700000000123456789)
	if err := os.WriteFile(trimmedPath, []byte("1700000000123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readInputMark(trimmedPath)
	if err != nil {
		t.Fatalf("readInputMark failed on trailing newline: %v", err)
	}
	if got.UnixNano() != wantNS {
		t.Fatalf("readInputMark = %d, want %d", got.UnixNano(), wantNS)
	}

	corruptPath := filepath.Join(dir, "mark-corrupt")
	if err := os.WriteFile(corruptPath, []byte("not-a-timestamp"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad, err := readInputMark(corruptPath)
	if err == nil {
		t.Fatal("expected error for corrupt mark file")
	}
	if !bad.IsZero() {
		t.Fatalf("readInputMark returned non-zero time %v on parse error, want zero time", bad)
	}
}
