//go:build unix

package hubedge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func getBody(t *testing.T, rawURL string) string {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get(rawURL)
	requireNoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	requireNoError(t, err)
	return string(body)
}

// Reproduces #10826 (HI-CE1): if the active slot becomes busy while the standby is starting,
// SwitchIfIdle drops the standby and leaves the active slot serving; once idle again, the
// switch succeeds, and an unconditional Switch ("Update now" / rollback) still proceeds
// even while busy.
func TestSwitchIfIdleAbortsWhenActiveBecomesBusyDuringPreflight(t *testing.T) {
	gate, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = gate.Close() })
	t.Setenv("HUBEDGE_TEST_STANDBY_ADDR", gate.Addr().String())

	te := startEdge(t, "v1", nil)
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("initial slot = %q, want v1 a", got)
	}

	// Start an idle-checked switch while v1 is idle; the standby pauses on the TCP gate.
	standbyReached := make(chan net.Conn, 1)
	go func() {
		if c, err := gate.Accept(); err == nil {
			standbyReached <- c
		}
	}()
	switchResult := make(chan string, 1)
	go func() {
		u := te.url + "/switch?idle=1&kind=" + KindUpdate + "&to=" + url.QueryEscape(te.binary("gate-standby"))
		switchResult <- getBody(t, u)
	}()

	conn := receiveWithin(t, standbyReached, 5*time.Second, "standby did not reach preflight gate")

	// Mark v1 busy while the standby is starting, then release the gate so preflight finishes.
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatalf("toggle busy = %q", got)
	}
	_ = conn.Close()

	if got := receiveWithin(t, switchResult, 5*time.Second, "SwitchIfIdle did not return"); got != "switch: busy" {
		t.Fatalf("SwitchIfIdle while busy = %q, want %q", got, "switch: busy")
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("slot after busy abort = %q, want v1 a still serving", got)
	}

	// Once idle again, SwitchIfIdle succeeds and hands over to v2.
	if got := getBody(t, te.url+"/busy?on=0"); got != "busy=false" {
		t.Fatalf("clear busy = %q", got)
	}
	u := te.url + "/switch?idle=1&kind=" + KindUpdate + "&expect=2&to=" + url.QueryEscape(te.binary("v2"))
	if got := getBody(t, u); !strings.HasPrefix(got, "v2 b ") && !strings.Contains(got, "switch: <nil>") {
		// On release the HTTP server may close or return nil; verify v2 is now serving below.
		t.Logf("switch response while releasing: %q", got)
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v2 b ") {
		t.Fatalf("slot after idle retry = %q, want v2 b", got)
	}

	// Mark v2 busy and verify an unconditional Switch ("Update now") still switches without waiting for idle.
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatalf("mark v2 busy = %q", got)
	}
	u = te.url + "/switch?kind=" + KindUpdate + "&expect=3&to=" + url.QueryEscape(te.binary("v3"))
	_ = getBody(t, u)
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v3 a ") {
		t.Fatalf("slot after Update now = %q, want v3 a", got)
	}
}

// checkIdle ignores replies with a stale sequence number and processes a racing MsgConfirmed.
func TestCheckIdleIgnoresStaleSeqAndHandlesConfirmed(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	e := &edge{
		o:            Options{ReleaseWait: 2 * time.Second, Logf: func(string, ...any) {}},
		ctx:          context.Background(),
		confirmBuild: 2,
		confirmBy:    time.NewTimer(time.Minute),
	}
	defer e.clearConfirm()

	p := &proc{
		name:   "a",
		out:    &lineWriter{w: pw},
		msgs:   make(chan Msg, 4),
		exited: make(chan struct{}),
	}
	p.setHello(Msg{T: MsgHello, Build: 2})

	asked := make(chan Msg, 1)
	go func() {
		var m Msg
		if json.NewDecoder(pr).Decode(&m) == nil {
			asked <- m
		}
	}()

	errCh := make(chan error, 1)
	go func() { errCh <- e.checkIdle(p) }()

	ask := receiveWithin(t, asked, 2*time.Second, "edge did not send ask_idle")
	if ask.T != MsgAskIdle || ask.Seq != 1 {
		t.Fatalf("ask = %+v, want ask_idle seq=1", ask)
	}

	// Send a stale idle reply (wrong seq), a racing confirmed message, and finally the matching busy reply.
	p.msgs <- Msg{T: MsgIdle, Seq: 99, OK: true}
	p.msgs <- Msg{T: MsgConfirmed}
	p.msgs <- Msg{T: MsgIdle, Seq: ask.Seq, OK: false}

	err := receiveWithin(t, errCh, 2*time.Second, "checkIdle did not return")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("checkIdle err = %v, want ErrBusy", err)
	}
	if e.confirmBy != nil {
		t.Fatal("racing MsgConfirmed was dropped during checkIdle")
	}
}

func TestSlotNeedsBothLocalAndNativeReleaseChecks(t *testing.T) {
	s := &Slot{}
	if s.idleForRelease() {
		t.Fatal("no idle authority")
	}
	s.SetIdle(func() bool { return true })
	if s.idleForRelease() {
		t.Fatal("missing native check allowed release")
	}
	s.SetReleaseCheck(func() bool { return false })
	if s.idleForRelease() {
		t.Fatal("cached idle overruled a busy native task")
	}
	s.SetReleaseCheck(func() bool { return true })
	if !s.idleForRelease() {
		t.Fatal("positive proof not honored")
	}
	s.SetIdle(func() bool { return false })
	if s.idleForRelease() {
		t.Fatal("native idle overruled a busy local task")
	}
}

func TestControlledSwitchRequiresIdleBeforeRelease(t *testing.T) {
	te := startEdge(t, "v1", nil)
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatal(got)
	}
	u := te.url + "/switch?controlled=1&expect=2&to=" + url.QueryEscape(te.binary("v2"))
	if got := getBody(t, u); got != "switch: busy" {
		t.Fatalf("controlled switch did not wait: %q", got)
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("lost the serving slot: %q", got)
	}
}
