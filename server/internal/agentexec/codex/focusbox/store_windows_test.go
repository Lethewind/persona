//go:build windows && focuslab

package focusbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

type fake struct {
	found              string
	probeErr, writeErr error
	calls              atomic.Int32
	crash              bool
}

func (f *fake) Probe(Target, Message) (string, error) { return f.found, f.probeErr }
func (f *fake) Add(Target, Message) error {
	f.calls.Add(1)
	if f.crash {
		os.Exit(71)
	}
	return f.writeErr
}
func setup(t *testing.T) (Store, Target) {
	t.Helper()
	dir := t.TempDir()
	s := Open(dir)
	target := Target{"sid", dir, "B"}
	if e := s.Init(target); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Hold(target, "m", "private-text-173"); e != nil {
		t.Fatal(e)
	}
	return s, target
}
func TestSealedAndBound(t *testing.T) {
	s, target := setup(t)
	p := filepath.Join(s.dir, "outbox.dpapi")
	data, e := os.ReadFile(p)
	if e != nil || bytes.Contains(data, []byte("private-text-173")) {
		t.Fatal("plaintext", e)
	}
	if _, e = s.Hold(target, "m", "private-text-173"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Hold(target, "m", "changed"); e == nil {
		t.Fatal("reused id")
	}
	target.Thread = "A"
	if _, e = s.Hold(target, "m", "private-text-173"); e == nil {
		t.Fatal("wrong thread")
	}
	if e = s.Init(target); e == nil {
		t.Fatal("overwrote store")
	}
	data[len(data)-1] ^= 1
	if e = os.WriteFile(p, data, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Read(); e == nil {
		t.Fatal("accepted damaged state")
	}
}
func TestUnknownNoReplay(t *testing.T) {
	s, target := setup(t)
	f := &fake{writeErr: errors.New("lost")}
	state, e := s.Act("m", "release-once", f)
	if state != Unknown || e == nil {
		t.Fatal(state, e)
	}
	if _, e = s.Hold(target, "next", "second"); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"m", "next"} {
		if _, e = s.Act(id, "release-once", f); !errors.Is(e, ErrBlocked) {
			t.Fatal(e)
		}
	}
	for _, want := range []string{Unknown, Queued, Unknown, Consumed} {
		f.found = want
		if want == Unknown {
			f.found = ""
		}
		if state, e = s.Act("m", "check", f); e != nil || state != want {
			t.Fatal(state, e)
		}
	}
	if state, e = s.Act("next", "cancel", nil); e != nil || state != Cancelled {
		t.Fatal(state, e)
	}
	if f.calls.Load() != 1 {
		t.Fatal("replayed")
	}
}
func TestConcurrentContinue(t *testing.T) {
	s, _ := setup(t)
	f := &fake{}
	var w sync.WaitGroup
	for i := 0; i < 16; i++ {
		w.Add(1)
		go func() { defer w.Done(); s.Act("m", "release-once", f) }()
	}
	w.Wait()
	b, e := s.Read()
	if e != nil || b.Rows[0].State != Queued || f.calls.Load() != 1 {
		t.Fatal("concurrent write", e)
	}
}
func TestPendingOrUnreadable(t *testing.T) {
	for _, want := range []string{Held, Queued, Consumed} {
		s, _ := setup(t)
		f := &fake{found: want}
		if want == Held {
			f.probeErr = errors.New("offline")
		}
		state, e := s.Act("m", "release-once", f)
		if state != want || f.calls.Load() != 0 || (e != nil) != (want == Held) {
			t.Fatal(state, e)
		}
	}
}
func TestProcessDeath(t *testing.T) {
	if d := os.Getenv("FOCUS_CRASH_CHILD"); d != "" {
		Open(d).Act("m", "release-once", &fake{crash: true})
		t.Fatal("did not crash")
	}
	s, _ := setup(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessDeath$")
	cmd.Env = append(os.Environ(), "FOCUS_CRASH_CHILD="+s.dir)
	var ee *exec.ExitError
	if !errors.As(cmd.Run(), &ee) || ee.ExitCode() != 71 {
		t.Fatal("helper exit")
	}
	b, e := s.Read()
	if e != nil || b.Rows[0].State != Unknown {
		t.Fatal(e)
	}
	f := &fake{}
	if _, e = s.Act("m", "release-once", f); !errors.Is(e, ErrBlocked) || f.calls.Load() != 0 {
		t.Fatal("replay")
	}
}

func TestUnrecognizedStateBlocksRelease(t *testing.T) {
	s, _ := setup(t)
	if err := s.with(nil, func(b *Box, save func() error) error {
		b.Rows[0].State = "future"
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	tx := &fake{}
	state, err := Open(s.dir).Act("m", "release-once", tx)
	if !errors.Is(err, ErrBlocked) || state != "future" || tx.calls.Load() != 0 {
		t.Fatalf("state = %q, err = %v, submissions = %d", state, err, tx.calls.Load())
	}
}

func TestFocusLabCapacity(t *testing.T) {
	s := Open(t.TempDir())
	target := Target{"session", t.TempDir(), "thread"}
	if err := s.Init(target); err != nil {
		t.Fatal(err)
	}
	if err := s.with(nil, func(b *Box, save func() error) error {
		for i := 0; i < rowLimit; i++ {
			b.Rows = append(b.Rows, Message{ID: MessageID(fmt.Sprint(i)), State: Held, Text: "held"})
		}
		b.Rows[0].State = Unknown
		b.Rows[1].State = Queued
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(target, "next", "test"); err == nil {
		t.Fatal("lost unresolved row")
	}
	b, _ := s.Read()
	if !b.Full() {
		t.Fatal("missing full flag")
	}
	if _, err := s.Act("2", "cancel", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(target, "next", "test"); err != nil {
		t.Fatal(err)
	}
	b, err := s.Read()
	if err != nil || b.Version != 2 || !b.RetiredID("2") || len(b.Rows) != rowLimit || b.Rows[0].State != Unknown || b.Rows[1].State != Queued || b.Rows[2].ID != "3" {
		t.Fatal("compaction corrupted order")
	}
	if err := s.Confirm(b, "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(target, "2", "test"); err == nil {
		t.Fatal("cancelled replay")
	}
	if _, err := s.Hold(target, "later", "test"); err != nil {
		t.Fatal(err)
	}
	b, _ = s.Read()
	if !b.RetiredID("1") || !b.RetiredID("2") || b.Rows[0].State != Unknown {
		t.Fatal("lost tombstone")
	}
	if _, err := s.Act("3", "cancel", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(target, "1", "test"); err == nil {
		t.Fatal("consumed replay")
	}
	for i := 0; i < retiredLimit; i++ {
		b.Retired[fmt.Sprint(i)] = true
	}
	b.Rows[1].State = Cancelled
	if !b.Full() {
		t.Fatal("retention exhausted")
	}
}
