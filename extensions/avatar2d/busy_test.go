package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

func jsonBody(v any) io.Reader { b, _ := json.Marshal(v); return bytes.NewReader(b) }

// recordBusy runs b's reporter for the test and returns what it reports.
func recordBusy(t *testing.T, b *busy, fail func(int) bool) <-chan int {
	t.Helper()
	reports := make(chan int, 64)
	go b.run(t.Context(), func(n int) error {
		reports <- n
		if fail != nil && fail(n) {
			return errors.New("hub gone")
		}
		return nil
	})
	return reports
}
func nextBusy(t *testing.T, reports <-chan int) int {
	t.Helper()
	select {
	case n := <-reports:
		return n
	case <-time.After(30 * time.Second):
		t.Fatal("no busy report")
		return -1
	}
}
func quietBusy(t *testing.T, reports <-chan int, d time.Duration) {
	t.Helper()
	select {
	case n := <-reports:
		t.Fatal("unexpected busy report", n)
	case <-time.After(d):
	}
}

func TestBusyReportsEachChange(t *testing.T) {
	b := newBusy()
	reports := recordBusy(t, b, nil)
	for _, step := range []struct{ delta, want int64 }{{1, 1}, {1, 2}, {-1, 1}, {-1, 0}} {
		b.add(step.delta)
		if n := nextBusy(t, reports); int64(n) != step.want {
			t.Fatalf("after %+d reported %d, want %d", step.delta, n, step.want)
		}
	}
	// Zero is the hub's starting point: nothing more to say.
	quietBusy(t, reports, 100*time.Millisecond)
	var none *busy
	none.add(1) // the serve command has no hub
}

func TestBusyRefreshesWhileCallsGoOn(t *testing.T) {
	old := busyRefresh
	busyRefresh = 20 * time.Millisecond
	t.Cleanup(func() { busyRefresh = old })
	b := newBusy()
	failed := false
	reports := recordBusy(t, b, func(n int) bool {
		// The first "no calls" report fails, as when the hub's pipe is busy.
		if n == 0 && !failed {
			failed = true
			return true
		}
		return false
	})
	b.add(1)
	// The count is reported again well within the hub's 30-minute hold.
	for range 3 {
		if n := nextBusy(t, reports); n != 1 {
			t.Fatal("reported", n, "while a call goes on")
		}
	}
	b.add(-1)
	for n := nextBusy(t, reports); n != 0; n = nextBusy(t, reports) {
	}
	// The failed 0 is sent again at the next tick, then the reporter is quiet.
	if n := nextBusy(t, reports); n != 0 {
		t.Fatal("retry reported", n)
	}
	quietBusy(t, reports, 100*time.Millisecond)
}

// A call counts from its launch until it is over, whether the voice side ends
// it or it fails.
func TestBusyWhileCallsRun(t *testing.T) {
	svc := testService(t)
	svc.app.busy = newBusy()
	reports := recordBusy(t, svc.app.busy, nil)
	video := Doc{"width": 448, "height": 768}

	urlA, arrivedA, releaseA := fakeRoom(t)
	launchCall(t, svc, "room-a", urlA, video)
	if n := nextBusy(t, reports); n != 1 {
		t.Fatal("first call reported", n)
	}
	<-arrivedA
	urlB, arrivedB, releaseB := fakeRoom(t)
	launchCall(t, svc, "room-b", urlB, video)
	if n := nextBusy(t, reports); n != 2 {
		t.Fatal("second call reported", n)
	}
	<-arrivedB

	// A launch that is refused starts no call.
	w := httptest.NewRecorder()
	svc.launch(w, httptest.NewRequest("POST", "/launch", jsonBody(Doc{"room_name": "room-a", "url": urlA, "token": "t"})))
	if w.Code != 409 {
		t.Fatal("duplicate launch", w.Code)
	}

	// The voice side ends the first call.
	r := httptest.NewRequest("DELETE", "/launch/room-a", nil)
	r.SetPathValue("sid", "room-a")
	svc.end(httptest.NewRecorder(), r)
	releaseA()
	if rec := waitRecord(t, svc, 1); rec["end"] != "ended" {
		t.Fatal("first call ended as", rec["end"])
	}
	if n := nextBusy(t, reports); n != 1 {
		t.Fatal("after the first call reported", n)
	}

	// The second call fails on its own.
	releaseB()
	if rec := waitRecord(t, svc, 2); rec["end"] != "error" {
		t.Fatal("second call ended as", rec["end"])
	}
	if n := nextBusy(t, reports); n != 0 {
		t.Fatal("after the failed call reported", n)
	}
	quietBusy(t, reports, 200*time.Millisecond)
}

// What the hub receives: a host.busy event with the number of calls.
func TestBusyOnTheWire(t *testing.T) {
	d := t.TempDir()
	socket := filepath.Join(d, "a.sock")
	if len(socket) >= 104 {
		t.Skip("unix path too long")
	}
	t.Setenv("PERSONA_EXTENSION_SOCKET", socket)
	a := &app{busy: newBusy()}
	in, rpc := io.Pipe()
	out, writer := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer in.Close()
	defer out.Close()
	go func() { _ = ext.Serve(ctx, in, writer, programFor(a)); writer.Close() }()
	frames := make(chan Doc, 64)
	go func() {
		dec := json.NewDecoder(out)
		for {
			var msg Doc
			if dec.Decode(&msg) != nil {
				close(frames)
				return
			}
			frames <- msg
		}
	}()
	// Invalid settings keep the engine from starting; the reporter still runs.
	if err := json.NewEncoder(rpc).Encode(Doc{"id": "1", "method": "initialize", "params": Doc{"protocol": 1, "extension": Doc{"id": "avatar2d", "data_dir": d}, "config": Doc{"listen": "invalid"}}}); err != nil {
		t.Fatal(err)
	}
	busyEvent := func() Doc {
		t.Helper()
		deadline := time.After(30 * time.Second)
		for {
			select {
			case msg, ok := <-frames:
				if !ok {
					t.Fatal("the program closed its output")
				}
				if msg["id"] == "1" && msg["error"] != nil {
					t.Fatal(msg)
				}
				if msg["event"] == "host.busy" {
					return msg["params"].(Doc)
				}
			case <-deadline:
				t.Fatal("no host.busy event")
			}
		}
	}
	// Wait for initialize to be answered before counting calls.
	for msg := range frames {
		if msg["id"] == "1" {
			if msg["error"] != nil {
				t.Fatal(msg)
			}
			break
		}
	}
	a.busy.add(1)
	if p := busyEvent(); p["sessions"] != 1. || len(p) != 1 {
		t.Fatal("call started:", p)
	}
	a.busy.add(-1)
	if p := busyEvent(); p["sessions"] != 0. {
		t.Fatal("call ended:", p)
	}
	rpc.Close()
}
