//go:build unix

package hubedge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testExternalEdge struct {
	addr    string
	runDir  string
	control string
	cancel  context.CancelFunc
	done    chan error
}

func startExternalEdge(t *testing.T, tweak ...func(*Options)) *testExternalEdge {
	t.Helper()
	dir, err := os.MkdirTemp("", "hex") // short path for Unix socket limit on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(dir, "hub-edge.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	opts := Options{
		Listeners:     []net.Listener{ln},
		RunDir:        dir,
		Control:       control,
		Version:       "edge-ext-test",
		ExternalSlots: true,
		Logf:          t.Logf,
		HoldMax:       10 * time.Second,
		StandbyWait:   5 * time.Second,
		ReleaseWait:   5 * time.Second,
		ActivateWait:  5 * time.Second,
	}
	for _, fn := range tweak {
		fn(&opts)
	}
	go func() {
		done <- Run(ctx, opts)
	}()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		if _, err := Status(control); err == nil {
			break
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("external edge control socket did not come up")
		}
	}
	te := &testExternalEdge{addr: ln.Addr().String(), runDir: dir, control: control, cancel: cancel, done: done}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("external edge did not stop cleanly")
		}
	})
	return te
}

func startMockExternalSlot(t *testing.T, control, addr, name, version string, build int64, forceStandby bool, failSelfCheck string) (*Slot, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	slot, err := Register(ctx, control, name, forceStandby, version, build)
	if err != nil {
		cancel()
		t.Fatalf("Register(%s): %v", name, err)
	}
	slot.SetIdle(func() error { return nil })
	slot.SetReleaseCheck(func() error { return nil })
	slot.Hello(version, build)

	var srv *http.Server
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer slot.Close()
		if slot.Standby {
			if failSelfCheck != "" {
				slot.Failed(failSelfCheck)
				return
			}
			if err := slot.StandbyReady(ctx); err != nil {
				return
			}
		}
		ln, err := slot.Listen(addr)
		if err != nil {
			slot.Failed(err.Error())
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/whoami", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "%s:%s", name, version)
		})
		srv = &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		slot.Ready()
		select {
		case <-slot.Released():
		case <-ctx.Done():
		}
		_ = srv.Shutdown(context.Background())
	}()
	stop := func() {
		cancel()
		wg.Wait()
	}
	t.Cleanup(stop)
	return slot, stop
}

func httpGetBody(t *testing.T, addr string) string {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get("http://" + addr + "/whoami")
	if err != nil {
		t.Fatalf("GET /whoami: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(body)
}

func waitStatus(t *testing.T, control string, cond func(Msg) bool, what string) Msg {
	t.Helper()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		if st, err := Status(control); err == nil && cond(st) {
			return st
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			st, err := Status(control)
			t.Fatalf("timed out waiting for %s (last status=%+v err=%v)", what, st, err)
		}
	}
}

func TestExternalSlotsBlueGreenHandoverZeroDrop(t *testing.T) {
	te := startExternalEdge(t)

	// Cold start: a request arriving before any slot registers waits on hold, then succeeds once blue is ready.
	coldResp := make(chan string, 1)
	go func() { coldResp <- httpGetBody(t, te.addr) }()
	select {
	case got := <-coldResp:
		t.Fatalf("cold-start request completed before any slot registered: %q", got)
	case <-time.After(40 * time.Millisecond):
	}

	blueSlot, stopBlue := startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
	if blueSlot.Standby {
		t.Fatal("first external slot on empty edge should start active, not standby")
	}
	if got := <-coldResp; got != "blue:v1" {
		t.Fatalf("cold-start queued request = %q, want blue:v1", got)
	}

	// Register green without --standby while blue is active: edge automatically assigns standby role.
	greenSlot, _ := startMockExternalSlot(t, te.control, te.addr, "green", "v2", 2, false, "")
	if !greenSlot.Standby {
		t.Fatal("second external slot registered while blue is active must be assigned standby")
	}
	waitStatus(t, te.control, func(st Msg) bool {
		return st.ExternalSlots && st.Slot == "blue" && st.StandbySlots["green"] == "standby"
	}, "green standby ready")

	// Follow the exact Docker switch.sh handover sequence:
	// 1) Hold new traffic on edge, 2) Stop old container (SIGTERM) to release single-writer lease, 3) Activate green.
	if _, err := Hold(te.control); err != nil {
		t.Fatalf("Hold: %v", err)
	}
	queuedDuringCutover := make(chan string, 1)
	go func() { queuedDuringCutover <- httpGetBody(t, te.addr) }()
	select {
	case got := <-queuedDuringCutover:
		t.Fatalf("request bypassed hold gate during cutover: %q", got)
	case <-time.After(40 * time.Millisecond):
	}

	// Stopping blue externally drops its control connection while edge keeps traffic queued.
	stopBlue()
	waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "" && st.Held }, "blue disconnected under hold")

	// Activate standby green even with active==nil.
	done, err := SwitchSlot(te.control, "green", 5*time.Second, nil)
	if err != nil {
		t.Fatalf("SwitchSlot(green): %v", err)
	}
	if done.Slot != "green" || done.Version != "v2" || done.Build != 2 {
		t.Fatalf("SwitchSlot reply = %+v, want green v2 build 2", done)
	}
	if got := <-queuedDuringCutover; got != "green:v2" {
		t.Fatalf("queued request during cutover = %q, want green:v2", got)
	}
	if got := httpGetBody(t, te.addr); got != "green:v2" {
		t.Fatalf("post-cutover request = %q, want green:v2", got)
	}
}

func TestExternalSlotsHoldIdlePolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		kind       string
		idleErr    error
		releaseErr error
		wantErr    string
		wantCheck  string
	}{
		{
			name:    "explicit deploy skips busy session",
			kind:    KindDeploy,
			idleErr: errors.New("conversation_turn"),
		},
		{
			name:       "explicit deploy skips offline device proof",
			kind:       KindDeploy,
			releaseErr: errors.New("device \"node\": device_offline"),
		},
		{
			name:       "explicit deploy skips unavailable roster",
			kind:       KindDeploy,
			releaseErr: errors.New("device_roster_unavailable"),
		},
		{
			name:      "planned update keeps the session gate",
			kind:      KindUpdate,
			idleErr:   errors.New("conversation_turn"),
			wantErr:   "conversation_turn",
			wantCheck: "session",
		},
		{
			name:       "planned update keeps the roster and native gate",
			kind:       KindUpdate,
			releaseErr: errors.New("device_roster_unavailable"),
			wantErr:    "device_roster_unavailable",
			wantCheck:  "release",
		},
		{
			name:      "legacy request without kind stays conservative",
			idleErr:   errors.New("conversation_turn"),
			wantErr:   "conversation_turn",
			wantCheck: "session",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := startExternalEdge(t)
			slot, _ := startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
			waitStatus(t, te.control, func(st Msg) bool {
				return st.Slot == "blue" && !st.Held
			}, "blue active")

			checks := make(chan string, 2)
			slot.SetIdle(func() error {
				checks <- "session"
				return tc.idleErr
			})
			slot.SetReleaseCheck(func() error {
				checks <- "release"
				return tc.releaseErr
			})

			_, err := command(te.control, Msg{T: MsgHold, Kind: tc.kind}, 5*time.Second, nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("explicit deploy hold: %v", err)
				}
				st, err := Status(te.control)
				if err != nil || !st.Held || st.Slot != "blue" {
					t.Fatalf("status after deploy hold = %+v, %v; want blue held", st, err)
				}
				select {
				case check := <-checks:
					t.Fatalf("explicit deploy hold ran the %s idle check", check)
				case <-time.After(100 * time.Millisecond):
				}

				// Holding and rolling back with Unhold preserve normal routing.
				if _, err := Unhold(te.control); err != nil {
					t.Fatalf("Unhold after deploy hold: %v", err)
				}
				if got := httpGetBody(t, te.addr); got != "blue:v1" {
					t.Fatalf("request after unhold = %q, want blue:v1", got)
				}
				return
			}

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("hold error = %v, want a refusal containing %q", err, tc.wantErr)
			}
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			for {
				select {
				case check := <-checks:
					if check == tc.wantCheck {
						goto checked
					}
				case <-timer.C:
					t.Fatalf("hold did not run the %s idle check", tc.wantCheck)
				}
			}
		checked:
			st, err := Status(te.control)
			if err != nil {
				t.Fatalf("status after refused hold: %v", err)
			}
			if st.Held {
				t.Fatal("a refused hold left the edge holding traffic")
			}
			if got := httpGetBody(t, te.addr); got != "blue:v1" {
				t.Fatalf("request after refused hold = %q, want blue:v1", got)
			}
		})
	}
}

func TestExternalSlotsStandbyFailureLeavesActiveServingAndUnholdWorks(t *testing.T) {
	te := startExternalEdge(t)
	startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
	waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "blue" && !st.Held }, "blue active")

	// A standby failing self-check must leave blue completely undisturbed.
	startMockExternalSlot(t, te.control, te.addr, "green", "v2-bad", 2, true, "contract DDL violation")
	waitStatus(t, te.control, func(st Msg) bool {
		_, present := st.StandbySlots["green"]
		return !present || strings.HasPrefix(st.StandbySlots["green"], "failed:")
	}, "green self-check failure observed")
	if _, err := SwitchSlot(te.control, "green", 2*time.Second, nil); err == nil {
		t.Fatal("SwitchSlot succeeded for failed standby slot")
	}
	if got := httpGetBody(t, te.addr); got != "blue:v1" {
		t.Fatalf("active slot disturbed after standby failure: got %q, want blue:v1", got)
	}

	// Hold followed by Unhold resumes traffic on blue (rollback path when cutover aborts before stopping old slot).
	if _, err := Hold(te.control); err != nil {
		t.Fatalf("Hold: %v", err)
	}
	heldResp := make(chan string, 1)
	go func() { heldResp <- httpGetBody(t, te.addr) }()
	select {
	case got := <-heldResp:
		t.Fatalf("request bypassed Hold: %q", got)
	case <-time.After(40 * time.Millisecond):
	}
	if _, err := Unhold(te.control); err != nil {
		t.Fatalf("Unhold: %v", err)
	}
	if got := <-heldResp; got != "blue:v1" {
		t.Fatalf("request after Unhold = %q, want blue:v1", got)
	}

	// Duplicate live slot name is rejected cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := Register(ctx, te.control, "blue", true, "v1-dup", 1); err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate slot registration error = %v, want already registered", err)
	}
}

func TestExternalSlotsActivationFailureCleansUpStandby(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failReason string
	}{
		{name: "timeout"},
		{name: "failed_message", failReason: "listen init failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := startExternalEdge(t, func(o *Options) {
				o.ActivateWait = 250 * time.Millisecond
			})
			_, stopBlue := startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
			waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "blue" && !st.Held }, "blue active")

			// Register green as standby; once activated, it listens on its slot socket but either hangs
			// without sending Ready (timeout) or reports Failed while keeping its control connection open.
			ctx, cancel := context.WithCancel(context.Background())
			greenSlot, err := Register(ctx, te.control, "green", true, "v2-stuck", 2)
			if err != nil {
				cancel()
				t.Fatalf("Register(green): %v", err)
			}
			greenSlot.Hello("v2-stuck", 2)

			_, port, err := net.SplitHostPort(te.addr)
			if err != nil {
				cancel()
				t.Fatalf("SplitHostPort(%q): %v", te.addr, err)
			}
			greenSock := filepath.Join(te.runDir, "slot-green-"+port+".sock")

			sockCreated := make(chan struct{})
			lnCh := make(chan net.Listener, 1)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer greenSlot.Close()
				if err := greenSlot.StandbyReady(ctx); err != nil {
					return
				}
				ln, lerr := greenSlot.Listen(te.addr)
				if lerr != nil {
					greenSlot.Failed(lerr.Error())
					return
				}
				lnCh <- ln
				close(sockCreated)
				if tc.failReason != "" {
					greenSlot.Failed(tc.failReason)
				}
				// Deliberately skip Ready and keep the control connection open; the edge must kill green.
				select {
				case <-greenSlot.Released():
				case <-ctx.Done():
				}
			}()
			t.Cleanup(func() {
				cancel()
				wg.Wait()
				select {
				case ln := <-lnCh:
					_ = ln.Close()
				default:
				}
			})

			waitStatus(t, te.control, func(st Msg) bool {
				return st.StandbySlots["green"] == "standby"
			}, "green standby ready")

			if _, err := Hold(te.control); err != nil {
				t.Fatalf("Hold: %v", err)
			}
			stopBlue()
			waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "" && st.Held }, "blue stopped under hold")

			if _, err := SwitchSlot(te.control, "green", 5*time.Second, nil); err == nil {
				t.Fatal("SwitchSlot(green) succeeded, want activation failure")
			}
			select {
			case <-sockCreated:
			case <-time.After(2 * time.Second):
				t.Fatal("green never created its slot socket during activation")
			}
			select {
			case <-greenSlot.Released():
			case <-time.After(2 * time.Second):
				t.Fatal("failed standby control connection was not closed by edge")
			}
			if _, err := os.Lstat(greenSock); !os.IsNotExist(err) {
				t.Fatalf("failed standby socket %s still exists (err=%v)", greenSock, err)
			}
			if st, err := Status(te.control); err != nil {
				t.Fatalf("Status after failed activation: %v", err)
			} else if _, stillListed := st.StandbySlots["green"]; stillListed {
				t.Fatalf("failed standby green still listed in Status: %+v", st.StandbySlots)
			}
			// Rollback: starting blue again restores traffic on the held edge without restarting edge.
			startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
			if got := httpGetBody(t, te.addr); got != "blue:v1" {
				t.Fatalf("rollback GET /whoami = %q, want blue:v1", got)
			}
		})
	}
}

func TestExternalSlotsConcurrentStatusAndHelloRaceFree(t *testing.T) {
	te := startExternalEdge(t)
	stopPoll := make(chan struct{})
	var pollWG sync.WaitGroup
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		for {
			select {
			case <-stopPoll:
				return
			default:
				_, _ = Status(te.control)
			}
		}
	}()
	defer func() {
		close(stopPoll)
		pollWG.Wait()
	}()

	_, stopBlue := startMockExternalSlot(t, te.control, te.addr, "blue", "v1", 1, false, "")
	waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "blue" && !st.Held }, "blue active")

	greenSlot, _ := startMockExternalSlot(t, te.control, te.addr, "green", "v2", 2, true, "")
	greenSlot.Hello("v2-updated", 2)
	waitStatus(t, te.control, func(st Msg) bool { return st.StandbySlots["green"] == "standby" }, "green standby ready")

	if _, err := Hold(te.control); err != nil {
		t.Fatalf("Hold: %v", err)
	}
	stopBlue()
	waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "" && st.Held }, "blue stopped")

	if _, err := SwitchSlot(te.control, "green", 5*time.Second, nil); err != nil {
		t.Fatalf("SwitchSlot(green): %v", err)
	}
	waitStatus(t, te.control, func(st Msg) bool { return st.Slot == "green" && !st.Held && st.Build == 2 }, "green active")
}
