//go:build unix

package hubedge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func historyProc(build int64) *proc {
	return &proc{name: "a", binary: "candidate", hello: Msg{Build: build}, msgs: make(chan Msg, 8), exited: make(chan struct{}), out: &lineWriter{w: io.Discard}}
}

func historyEdge(ctx context.Context, p *proc) *edge {
	e := &edge{ctx: ctx, o: Options{Logf: func(string, ...any) {}, ReleaseWait: time.Second, ActivateWait: time.Second}, reqs: make(chan switchReq)}
	e.setActive(p)
	return e
}

// HUBEDGE-COMMIT-FENCE (#21570, #21295). A late ready or failure after the
// journal claims commit cannot initiate rollback across the fence.
func TestEdgeCommitFenceHistory(t *testing.T) {
	rng := historyRNG(0x6a7a0f3357c77f5e)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			build := 1 + rng.Int64N(20000)
			p := historyProc(build)
			e := historyEdge(t.Context(), nil)
			claimed := make(chan struct{})
			fence := errors.New("commit claimed")
			e.o.ClaimActivationRollback = func(got int64, controlled bool) error {
				if got != build || !controlled {
					t.Error(i, got, controlled)
				}
				close(claimed)
				return fence
			}
			done := make(chan error, 1)
			go func() { done <- e.awaitActivation(p, true, nil) }()
			<-claimed
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatal(i, "abandoned protected slot", err)
			default:
			}
			if i%3 == 1 {
				p.msgs <- Msg{T: MsgFailed, Reason: "startup failed"}
			} else if i%3 == 2 {
				close(p.msgs)
			} else {
				p.msgs <- Msg{T: MsgReady}
			}
			if i%3 != 0 {
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatal(i, "released the fence before process exit", err)
				default:
				}
				close(p.exited)
			}
			err := <-done
			if i%3 == 0 && err != nil || i%3 != 0 && (!errors.Is(err, errUpdateRecovery) || !errors.Is(err, fence)) || p.released.Load() {
				t.Fatal(i, err, "incorrect commit ownership")
			}
		}
	})
}

// HUBEDGE-CONTROLLED-WAIT (#21295). Both cold and hot activation accept a
// readiness time between the ordinary and controlled deadlines.
func TestEdgeControlledWaitHistory(t *testing.T) {
	rng := historyRNG(0xe0f83e70becebe16)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			e := historyEdge(t.Context(), nil)
			p := historyProc(2)
			claims := 0
			e.o.ClaimActivationRollback = func(int64, bool) error { claims++; return errors.New("commit claimed") }
			var wait time.Duration
			switch i % 3 {
			case 0:
				wait = e.o.ActivateWait + time.Nanosecond
			case 1:
				wait = ControlledActivateWait - time.Nanosecond
			case 2:
				wait = time.Second + time.Duration(rng.Int64N(int64(ControlledActivateWait-2*time.Second)))
			}
			time.AfterFunc(wait, func() { p.msgs <- Msg{T: MsgReady} })
			err := e.awaitActivation(p, true, nil)
			if err != nil || claims != 0 {
				t.Fatalf("trace %d, wait %s, rollback claims %d: %v", i, wait, claims, err)
			}
		}
	})
}

func controlExchange(t *testing.T, e *edge, m Msg) Msg {
	t.Helper()
	a, b := net.Pipe()
	defer b.Close()
	go e.serveControl(a)
	if err := json.NewEncoder(b).Encode(m); err != nil {
		t.Fatal(err)
	}
	var got Msg
	if err := json.NewDecoder(b).Decode(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// HUBEDGE-PROTOCOL-ADVERT (#21971). Older combinations of hooks advertise
// exactly the operations supported by the installed edge.
func TestEdgeProtocolAdvertHistory(t *testing.T) {
	rng := historyRNG(0x5101965fec055e02)
	for i := range 128 {
		flags := i % 16
		if i >= 16 {
			flags = rng.IntN(16)
		}
		e := historyEdge(t.Context(), nil)
		if flags&1 != 0 {
			e.o.AdmitStart = func(string) (bool, error) { return true, nil }
		}
		if flags&2 != 0 {
			e.o.AdmitSwitch = func(Msg) error { return nil }
		}
		if flags&4 != 0 {
			e.o.RestoreUpdate = func(int64, error) (string, bool, error) { return "", false, nil }
		}
		if flags&8 != 0 {
			e.o.ClaimActivationRollback = func(int64, bool) error { return nil }
		}
		st := controlExchange(t, e, Msg{T: MsgStatus})
		wantVersion := 0
		if flags == 15 {
			wantVersion = CutoverProto
		}
		if st.Proto != Proto || st.RecoveryGate != (flags&3 == 3) || st.ClientCompatOverride != st.RecoveryGate || st.Controlled != st.RecoveryGate || st.CutoverProto != wantVersion {
			t.Fatal(flags, st)
		}
	}
}

// HUBEDGE-PREVIOUS-SLOT (#20419). The slot and the CLI use the same admission
// for both paths; check every pair of executable, directory and missing input.
func TestEdgePreviousSlotHistory(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "hub")
	if err := os.WriteFile(binary, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := []string{binary, "relative", dir, filepath.Join(dir, "missing"), ""}
	rng := historyRNG(0x18d880b8a17874ff)
	for i := range 128 {
		a, b := i%5, (i/5)%5
		if i >= 25 {
			a, b = rng.IntN(5), rng.IntN(5)
		}
		msg := Msg{T: MsgSwitch, Binary: paths[a], Prev: paths[b]}
		var out bytes.Buffer
		p := historyProc(2)
		p.out = &lineWriter{w: &out}
		e := historyEdge(t.Context(), p)
		admitted := 0
		sentinel := errors.New("end of admission")
		e.o.AdmitSwitch = func(Msg) error { admitted++; return sentinel }
		cliErr := e.requestSwitch(switchReq{m: msg})
		if err := e.fromActive(p, msg); err != nil {
			t.Fatal(i, err)
		}
		var got Msg
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(i, err)
		}
		want := a == 0 && (b == 0 || b == 4)
		if got.T != MsgSwitchFailed || cliErr == nil || got.Reason != cliErr.Error() || errors.Is(cliErr, sentinel) != want || want && admitted != 2 || !want && admitted != 0 {
			t.Fatal(i, got, admitted, cliErr)
		}
	}
}

// HUBEDGE-SLOT-NAME (#6052). Several failed standbys must use the name
// opposite the live slot and must preserve socket identities they inherited.
func TestEdgeSlotNameHistory(t *testing.T) {
	rng := historyRNG(0x2b8c279a30740c4c)
	dir := t.TempDir()
	binary, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	ln := &singleConnListener{closed: make(chan struct{})}
	p := historyProc(4)
	e := historyEdge(t.Context(), p)
	e.o.RunDir = dir
	e.o.Listeners = []net.Listener{ln}
	prev := map[string]os.FileInfo{}
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(dir, "slot-"+name+"-8080.sock")
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		prev[path], _ = os.Stat(path)
	}
	for i := range 6 {
		if i > 1 && rng.IntN(3) == 0 {
			p = historyProc(4)
			p.name = "b"
			e.setActive(p)
		}
		standby, err := e.spawn(binary, true)
		if err != nil {
			t.Fatal(err)
		}
		<-standby.exited
		if standby.name == p.name || e.current() != p {
			t.Fatal(i, "failed standby reused the active name")
		}
		for path, was := range prev {
			now, err := os.Stat(path)
			if err != nil || !os.SameFile(was, now) {
				t.Fatal(i, path, err)
			}
		}
	}
}

// HUBEDGE-READER-CLOSE (#20419) and M18. Reap must release a reader blocked
// on a full mailbox, close its actual pipe FD, and preserve final confirmation.
func TestEdgeReaderCloseHistory(t *testing.T) {
	rng := historyRNG(0x58a7b52440a2120b)
	for i := range 128 {
		p := historyProc(int64(i + 1))
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		reaped := make(chan struct{})
		done := make(chan struct{})
		go func() { p.readControl(r, reaped); close(done) }()
		count := 9 + rng.IntN(16)
		enc := json.NewEncoder(w)
		// A receipt from preflight cannot confirm a later activation.
		if err := enc.Encode(Msg{T: MsgConfirmed}); err != nil {
			t.Fatal(err)
		}
		if err := enc.Encode(Msg{T: MsgReady}); err != nil {
			t.Fatal(err)
		}
		for range count {
			if err := enc.Encode(Msg{T: MsgProgress}); err != nil {
				t.Fatal(err)
			}
		}
		confirm := i%3 != 1
		if confirm {
			if err := enc.Encode(Msg{T: MsgConfirmed}); err != nil {
				t.Fatal(err)
			}
		}
		if err := enc.Encode(Msg{T: MsgFailed, Reason: "database startup failed"}); err != nil {
			t.Fatal(err)
		}
		w.Close()
		close(reaped)
		<-done
		if _, err := r.Stat(); !errors.Is(err, os.ErrClosed) || p.confirmed.Load() != confirm {
			t.Fatal(i, "terminal evidence or reader ownership lost", err)
		}
		// Exit can win the supervisor select even with a full mailbox.
		close(p.exited)
		if err := historyEdge(t.Context(), nil).await(p, MsgStandby, time.Second); err == nil || err.Error() != "database startup failed" {
			t.Fatal(i, "lost terminal failure", err)
		}
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			e := historyEdge(ctx, p)
			e.confirmBuild = p.hello.Build
			e.confirmBy = time.NewTimer(time.Hour)
			done := make(chan error, 1)
			go func() { done <- e.supervise() }()
			synctest.Wait()
			if (e.confirmBy == nil) != confirm {
				t.Fatal(i, "watchdog disagrees with terminal evidence")
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(i, err)
			}
			e.clearConfirm()
		})
	}
}

// HUBEDGE-RESTORE-ERROR (#20419). A restoration error remains terminal. The
// only exception is a matching live committed build, as judged by the journal.
func TestEdgeRestoreErrorHistory(t *testing.T) {
	rng := historyRNG(0x87ba5654c417facb)
	for i := range 128 {
		build := 2 + rng.Int64N(500)
		p := historyProc(build)
		flags := i % 8
		if flags&1 != 0 {
			close(p.exited)
		}
		e := historyEdge(t.Context(), p)
		e.confirmBuild = build
		if flags&2 != 0 {
			e.confirmBuild--
		}
		e.restoreBuild = e.confirmBuild
		cause := errors.New("restore interrupted")
		if flags&4 != 0 {
			cause = ErrUpdateCommitted
		}
		calls := 0
		e.o.RestoreUpdate = func(id int64, reason error) (string, bool, error) {
			calls++
			if id != e.confirmBuild || reason != nil {
				t.Fatal(i, id, reason)
			}
			return "partial", true, cause
		}
		err := e.unconfirmed()
		if flags == 4 {
			if err != nil {
				t.Fatal(i, err)
			}
		} else if !errors.Is(err, cause) || !errors.Is(err, errUpdateRecovery) {
			t.Fatal(i, err)
		}
		if calls != 1 || e.retry != nil || e.current() != p {
			t.Fatal(i, "restarted after partial restoration")
		}
	}
}

// HUBEDGE-WATCHDOG (#20829), M08/G13. A live rollback preflight can fail
// repeatedly after files were restored. Observe the actual retry timer, late
// confirmation, an intervening crash, and the final cold-start admission.
func TestEdgeRestoredTargetHistory(t *testing.T) {
	rng := historyRNG(0x6af64e4c34d333b7)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			ctx, cancel := context.WithCancel(t.Context())
			p := historyProc(42)
			e := historyEdge(ctx, p)
			e.confirmBuild, e.restoreBuild, e.previousBuild = 42, 42, 41
			e.confirmBy = time.NewTimer(time.Millisecond)
			restores, preflights := 0, 0
			target := fmt.Sprintf("restored-%d", i)
			cause := errors.New("restored cold admission")
			e.o.RestoreUpdate = func(build int64, why error) (string, bool, error) {
				restores++
				if build != 42 || why != nil {
					t.Fatal(i, build, why)
				}
				return target, true, nil
			}
			e.o.AdmitSwitch = func(m Msg) error {
				preflights++
				if m.Binary != target || m.Expect != 41 || m.Kind != KindRollback {
					t.Error(i, m)
				}
				return errors.New("standby preflight unavailable")
			}
			cold := ""
			e.o.AdmitStart = func(binary string) (bool, error) { cold = binary; return false, cause }
			if err := e.unconfirmed(); err != nil {
				t.Fatal(i, err)
			}
			if e.current() != p || e.retryBinary != target || e.retry == nil || e.rollback == nil {
				t.Fatal(i, "live candidate lost rollback responsibility")
			}
			done := make(chan error, 1)
			go func() { done <- e.supervise() }()
			missed := maxFailedStarts + rng.IntN(4)
			for n := 1; n < missed; n++ {
				<-time.After(backoff(n) + time.Nanosecond)
				synctest.Wait()
			}
			if e.current() != p || e.held || p.released.Load() || e.failures != 0 {
				t.Fatal(i, "failed rollback preflights interrupted service or consumed cold retries")
			}
			p.msgs <- Msg{T: MsgConfirmed}
			synctest.Wait()
			close(p.exited)
			if err := <-done; !errors.Is(err, cause) || restores != 1 || cold != target || preflights != missed {
				t.Fatal(i, err, restores, cold, preflights, missed)
			}
			cancel()
		}
	})
}

// HUBEDGE-WATCHDOG (#20829). A crash first leaves the original timer armed
// while restart is backed off; timeout must discard the stale restart target.
func TestEdgeCrashWatchdogHistory(t *testing.T) {
	rng := historyRNG(0x6af64e4c34d333b7)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			p := historyProc(9)
			close(p.exited)
			e := historyEdge(t.Context(), p)
			e.confirmBuild, e.restoreBuild = 9, 9
			e.confirmBy = time.NewTimer(time.Duration(1+rng.IntN(950)) * time.Millisecond)
			cause := errors.New("restored target admitted")
			e.o.RestoreUpdate = func(id int64, err error) (string, bool, error) {
				if id != 9 || err != nil || e.retryBinary != p.binary {
					t.Fatalf("case %d: stale watchdog identity %d/%s", i, id, e.retryBinary)
				}
				return "restored", true, nil
			}
			e.o.AdmitStart = func(bin string) (bool, error) {
				if bin != "restored" {
					t.Fatal(i, bin)
				}
				return false, cause
			}
			if err := e.supervise(); !errors.Is(err, cause) || e.retryBinary != "" {
				t.Fatal(i, err, e.retryBinary)
			}
		}
	})
}

// HUBEDGE-SWITCH-RECEIPT (#20419), M16. Leave a wire request outstanding
// across caller cancellation. Its late failure must not satisfy a later call.
func TestEdgeSwitchReceiptHistory(t *testing.T) {
	rng := historyRNG(0x9f8dcc38d972296c)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			var wire bytes.Buffer
			s := &Slot{released: make(chan struct{}), out: &lineWriter{w: &wire}}
			ctx, cancel := context.WithCancel(t.Context())
			one, two := make(chan error, 1), make(chan error, 1)
			go func() { one <- s.Switch(ctx, "one", "", KindDeploy, 0) }()
			synctest.Wait()
			cancel()
			if !errors.Is(<-one, context.Canceled) {
				t.Fatal(i, "first caller did not cancel")
			}
			go func() { two <- s.Switch(t.Context(), "two", "", KindDeploy, 0) }()
			synctest.Wait()
			if bytes.Count(wire.Bytes(), []byte{'\n'}) != 1 {
				t.Fatal(i, "sent concurrent uncorrelated requests")
			}
			s.receive(Msg{T: MsgSwitchFailed, Reason: "first"})
			synctest.Wait()
			if bytes.Count(wire.Bytes(), []byte{'\n'}) != 2 {
				t.Fatal(i, "second request missing")
			}
			select {
			case err := <-two:
				t.Fatal(i, "used stale response", err)
			default:
			}
			event := rng.IntN(3)
			thirdCtx, cancelThird := context.WithCancel(t.Context())
			third := make(chan error, 1)
			go func() { third <- s.Switch(thirdCtx, "three", "", KindDeploy, 0) }()
			synctest.Wait()
			switch event {
			case 0:
				s.receive(Msg{T: MsgRelease})
			case 1:
				s.release()
			case 2:
				s.receive(Msg{T: MsgSwitchFailed, Reason: "second"})
			}
			err := <-two
			if event == 0 && err != nil || event == 1 && err == nil || event == 2 && (err == nil || err.Error() != "second") {
				t.Fatal(i, event, err)
			}
			cancelThird()
			if err := <-third; err == nil || event == 0 && !errors.Is(err, ErrReleased) {
				t.Fatal(i, "another caller received the owner's release", err)
			}
			if event == 0 {
				if err := s.Switch(t.Context(), "four", "", KindDeploy, 0); !errors.Is(err, ErrReleased) || bytes.Count(wire.Bytes(), []byte{'\n'}) != 2 {
					t.Fatal(i, "fresh switch after release", err)
				}
			}
		}
	})
}

// HUBEDGE-SHUTDOWN (#17281), M13. Closing the slot control stream cannot
// swallow the activation budget or cancellation. A canceled transition cannot
// call the journal or spawn another installation.
func TestEdgeShutdownHistory(t *testing.T) {
	rng := historyRNG(0xe26fa40b13f49a44)
	synctest.Test(t, func(t *testing.T) {
		for i := range 128 {
			p := historyProc(2)
			ctx, cancel := context.WithCancel(t.Context())
			e := historyEdge(ctx, p)
			within := time.Duration(2+rng.IntN(20)) * time.Second
			done := make(chan error, 1)
			go func() { done <- e.await(p, MsgReady, within) }()
			close(p.msgs)
			synctest.Wait()
			if i%2 == 0 {
				cancel()
				if !errors.Is(<-done, context.Canceled) {
					t.Fatal(i, "lost cancellation")
				}
			} else {
				if !errors.Is(<-done, errSlotTimeout) {
					t.Fatal(i, "lost timeout")
				}
				cancel()
			}
			e.o.RestoreUpdate = func(int64, error) (string, bool, error) { t.Fatal(i, "restored after shutdown"); return "", false, nil }
			e.o.AdmitStart = func(string) (bool, error) { t.Fatal(i, "started after shutdown"); return false, nil }
			if err := e.unconfirmed(); err != nil {
				t.Fatal(i, err)
			}
			if err := e.startServing("unused"); !errors.Is(err, context.Canceled) {
				t.Fatal(i, err)
			}
		}
	})
}

// HUBEDGE-SUPERVISE-EXIT (#20853). Run owns adopted listeners from entry,
// including a directory or admission failure while the parent remains live.
func TestEdgeSuperviseExitHistory(t *testing.T) {
	rng := historyRNG(0x746461e84a69078b)
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 128 {
		ls := make([]net.Listener, 1+rng.IntN(3))
		for j := range ls {
			ls[j] = &singleConnListener{closed: make(chan struct{})}
		}
		o := Options{Listeners: ls, RunDir: dir, AdmitStart: func(string) (bool, error) { return false, errors.New("admission failed") }}
		if i%2 == 0 {
			o.RunDir = filepath.Join(file, "child")
		}
		if err := Run(t.Context(), o); err == nil || t.Context().Err() != nil {
			t.Fatal(i, err)
		}
		for _, l := range ls {
			select {
			case <-l.(*singleConnListener).closed:
			default:
				t.Fatal(i, "leaked adopted listener")
			}
		}
	}
}

// HUBEDGE-FIXTURE-READY (#3955). A socket path and a responding stale version
// both precede the fixture's own successful status receipt.
func TestEdgeFixtureReadyHistory(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "edge-ready-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rng := historyRNG(0x3327a7e5bdba6a45)
	for i := range 6 {
		version := fmt.Sprintf("v%d", 1+rng.IntN(400))
		te := testEdge{t: t, control: path}
		ready := make(chan struct{})
		go func() { te.waitControl(version); close(ready) }()
		for _, reply := range []Msg{{T: MsgStatus, Proto: Proto, Version: "old"}, {T: MsgStatus, Version: version}, {T: MsgStatus, Proto: Proto, Version: version}} {
			c, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			var req Msg
			if err := json.NewDecoder(c).Decode(&req); err != nil || req.T != MsgStatus {
				t.Fatal(i, req, err)
			}
			select {
			case <-ready:
				t.Fatal(i, "fixture started before status")
			default:
			}
			if err := json.NewEncoder(c).Encode(reply); err != nil {
				t.Fatal(err)
			}
			c.Close()
		}
		<-ready
	}
}

// E3. The pipe write must use the release deadline, even when the child does
// not read a single byte. The sole process waiter can still report exit.
func TestEdgeReleasePipeBudgetHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		p := historyProc(2)
		p.out = &lineWriter{w: a}
		e := historyEdge(t.Context(), p)
		start := time.Now()
		time.AfterFunc(e.o.ReleaseWait/2, func() { close(p.exited) })
		if err := e.release(p); err != nil || time.Since(start) != e.o.ReleaseWait || !p.released.Load() {
			t.Fatal(err, time.Since(start))
		}
	})
}

// The control listener bounds an unterminated record and preserves the wire
// newline requirement on a short final frame.
func TestEdgeControlBoundsHistory(t *testing.T) {
	e := historyEdge(t.Context(), nil)
	for _, tc := range []struct{ wire, reply string }{
		{`{"t":"status","metadata":"` + strings.Repeat("x", 32<<10) + "\"}\n", MsgStatus},
		{strings.Repeat(" ", maxControlLine) + "\n", MsgDone},
		{strings.Repeat(" ", maxControlLine+1), MsgDone},
		{`{"t":"status"}`, ""},
	} {
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() { e.serveControl(a); close(done) }()
		_, err := io.WriteString(b, tc.wire)
		requireNoError(t, err)
		if tc.reply != "" {
			var got Msg
			requireNoError(t, json.NewDecoder(b).Decode(&got))
			if got.T != tc.reply || got.T == MsgDone && (got.OK || !strings.Contains(got.Reason, "exceeds")) {
				t.Fatal(got)
			}
		}
		b.Close()
		<-done
	}
}

// The registration record has a size limit. Subsequent control frames may arrive
// in the same write or after more than that many bytes over the slot's lifetime.
func TestExternalSlotKeepsPipelinedControlFrames(t *testing.T) {
	te := startExternalEdge(t)
	c, err := net.Dial("unix", te.control)
	requireNoError(t, err)
	defer c.Close()
	requireNoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(c, `{"t":"register","slot":"blue"}`+"\n"+`{"t":"hello","version":"pipelined"}`+"\n")
	requireNoError(t, err)
	var reply Msg
	requireNoError(t, json.NewDecoder(c).Decode(&reply))
	if reply.T != MsgRegistered || !reply.OK {
		t.Fatalf("registration failed: %+v", reply)
	}
	frame := `{"t":"future","data":"` + strings.Repeat("x", maxControlLine/4) + `"}` + "\n"
	for range 4 {
		_, err = io.WriteString(c, frame)
		requireNoError(t, err)
	}
	_, err = io.WriteString(c, `{"t":"ready"}`+"\n")
	requireNoError(t, err)
	waitStatus(t, te.control, func(st Msg) bool {
		return st.Slot == "blue" && st.Version == "pipelined" && !st.Held
	}, "ready after pipelined hello and later frames")
}

// M13 also applies to the serving supervisor after the scanner sees EOF.
// Cancellation can end it immediately. A slot exiting during its grace follows normal recovery.
func TestEdgeSuperviseControlEOFHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, stop := range []bool{true, false} {
			ctx, cancel := context.WithCancel(t.Context())
			p := historyProc(8)
			close(p.msgs)
			e := historyEdge(ctx, p)
			e.o.AdmitStart = func(string) (bool, error) { return false, io.ErrClosedPipe }
			done := make(chan error, 1)
			start := time.Now()
			go func() { done <- e.supervise() }()
			synctest.Wait()
			if stop {
				cancel()
			} else {
				time.AfterFunc(e.o.ReleaseWait/2, func() { close(p.exited) })
			}
			err := <-done
			if stop && (err != nil || time.Since(start) != 0) || !stop && (!errors.Is(err, io.ErrClosedPipe) || time.Since(start) != e.o.ReleaseWait/2+backoff(1)) {
				t.Fatal(stop, err, time.Since(start))
			}
			cancel()
		}
	})
}

func TestEdgeControlFrameCompatibility(t *testing.T) {
	var out bytes.Buffer
	w := lineWriter{w: &out}
	var want []byte
	for _, m := range []Msg{{T: MsgReady}, {T: MsgSwitchFailed, Reason: "quoted \"value\"\nnext line"}, {T: MsgStatus, Proto: Proto, Build: 7, RecoveryGate: true, Controlled: true, CutoverProto: CutoverProto}, {T: "future", Phase: "<next>"}} {
		frame, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, frame...)
		want = append(want, '\n')
		if err := w.send(m); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Fatalf("legacy frames %q, got %q", want, out.Bytes())
	}
}

func TestControlValidatesPathsWhileSupervisorIsBusy(t *testing.T) {
	binary, err := os.Executable()
	requireNoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		got := controlExchange(t, historyEdge(ctx, nil), Msg{T: MsgSwitch, Binary: binary, Prev: "relative/previous"})
		if got.T != MsgDone || got.OK || !strings.Contains(got.Reason, "not an absolute path") || time.Now() != start {
			t.Fatal("invalid switch queued behind another handover", got)
		}
	})
}

func TestPreflightRetainsMismatchAndReapFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := historyProc(9)
		p.msgs <- Msg{T: MsgHello, Proto: Proto, Build: 9}
		p.reaped = make(chan struct{})
		close(p.reaped) // socket cleanup still holds the final exit notification
		err := historyEdge(t.Context(), nil).preflight(p, 1)
		if !errors.Is(err, errUpdateRecovery) || !strings.Contains(err.Error(), "build 9, not 1") {
			t.Fatalf("preflight and cleanup errors: %v", err)
		}
	})
}

func TestReleaseWhileSwitchWaitsToWrite(t *testing.T) {
	var wire bytes.Buffer
	s := &Slot{released: make(chan struct{}), out: &lineWriter{w: &wire}}
	s.out.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- s.sendSwitch(Msg{T: MsgSwitch, Binary: "candidate"}) }()
	s.receive(Msg{T: MsgRelease})
	s.out.mu.Unlock()
	if err := <-done; !errors.Is(err, ErrReleased) || wire.Len() != 0 {
		t.Fatalf("release before write: got %v, sent %q", err, wire.Bytes())
	}
}

func TestEdgeSlotDoubleCloseHistory(t *testing.T) {
	// HUBEDGE-SLOT-NAME (#6052). A retired listener's second Close cannot
	// unlink another generation that has since bound its former path.
	dir, err := os.MkdirTemp("/tmp", "slot-close-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.sock")
	old, err := ListenSlot(path, &net.TCPAddr{Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	replacement, err := ListenSlot(path, old.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	_ = old.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("replacement socket", err)
	}
}
