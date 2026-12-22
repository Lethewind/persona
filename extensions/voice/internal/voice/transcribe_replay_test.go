package voice

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice/voicetest"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// trLiveProxy wraps a voicetest.Live stand-in so a test can hold or reject specific /v1/live handshakes.
func trLiveProxy(t *testing.T, s voicetest.Script, onLive func(n int, w http.ResponseWriter, r *http.Request) bool) (*httptest.Server, *lockedLog, *voicetest.Live) {
	t.Helper()
	live := voicetest.NewLive(t, s)
	base := "http" + strings.TrimPrefix(strings.TrimSuffix(live.URL(), "/v1/live"), "ws")
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var dials atomic.Int64
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/live" {
			n := int(dials.Add(1))
			if onLive != nil && onLive(n, w, r) {
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(gate.Close)

	id := fmt.Sprintf("test-live-proxy-%d", trFixtureProviderID.Add(1))
	wsURL := "ws" + strings.TrimPrefix(gate.URL, "http") + "/v1/live"
	_, srv, logs := speakPlugin(t, Config{
		Providers: []Provider{{ID: id, URL: wsURL, Dialect: DialectLive, Key: "k", DefaultModel: "m1"}},
		Default:   id + "/m1",
	})
	return srv, logs, live
}

// If a replay session starts and drops mid-audio while its peer is still dialing, and that last opening session then
// fails to start, the job must terminate with a fatal error so the manager can retry instead of silently completing
// the window as kept with zero transcription.
func TestReplayFailsWhenLastOpeningFailsAfterStartedSessionDropped(t *testing.T) {
	trFast(t)
	allowSecondFail := make(chan struct{})
	srv, logs, _ := trLiveProxy(t, voicetest.Script{
		Sentences: trScript[:2],
		DropAfter: map[int]float64{1: 0.5},
	}, func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 2 {
			select {
			case <-allowSecondFail:
			case <-r.Context().Done():
				return true
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	})

	tc := replayStart(t, srv, 40, trScript[:2])
	pcm := voicetest.PCM(voicetest.Script{Sentences: trScript[:2]}, 6.5)
	tc.stream(pcm, 1000)
	tc.send(extwire.TranscriptionFrame{Type: extwire.TFEnd})

	// Wait until session 1 has dropped and replayLost ran while session 2 is still dialing.
	waitFor(t, "session 1 dropped", func() bool {
		return strings.Contains(logs.String(), "lost after")
	})
	close(allowSecondFail)

	frames := tc.done()
	defer func() {
		if t.Failed() {
			t.Logf("frames=%+v\nlogs:\n%s", frames, logs.String())
		}
	}()
	errs := trOfType(frames, extwire.TFError)
	if len(errs) == 0 || !errs[0].Fatal || errs[0].Code != codeUpstreamUnavailable {
		t.Fatalf("expected fatal %s error, got errors=%+v windows=%+v done=%d",
			codeUpstreamUnavailable, errs, trOfType(frames, extwire.TFWindow), len(trOfType(frames, extwire.TFDone)))
	}
	if len(trOfType(frames, extwire.TFDone)) != 0 {
		t.Fatalf("job must not send done after all replay sessions failed")
	}
	if len(trOfType(frames, extwire.TFWindow)) != 0 {
		t.Fatalf("job must not silently emit a kept window when no session completed it: %+v", trOfType(frames, extwire.TFWindow))
	}
}

// A replay window that already has a session which finished writing its audio before closing must not be fatally
// aborted when another peer session drops mid-audio.
func TestReplayLostKeepsWindowWhenPeerFinishedWriting(t *testing.T) {
	srvConnCh := make(chan *websocket.Conn, 1)
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		srvConnCh <- c
	}))
	t.Cleanup(wsSrv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clientConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(wsSrv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.CloseNow()
	go func() {
		for {
			if _, _, err := clientConn.Read(ctx); err != nil {
				return
			}
		}
	}()
	srvConn := <-srvConnCh
	defer srvConn.CloseNow()

	pl := New(Config{}, "http://127.0.0.1:1", "t", log.New(io.Discard, "", 0))
	j := newTrJob(pl, srvConn, ctx, cancel, "")
	j.mode = modeReplay

	s1 := newTrSession(j, trVerbatim, nil, 0, "replay")
	s1.started = true
	s1.written.Store(true)
	s1.lost = true // upstream closed after s1 finished writing the window's audio

	s2 := newTrSession(j, trVerbatim, nil, 0, "replay")
	s2.started = true
	s2.lost = true // dropped mid-audio before finishing

	j.rw = &trReplayWin{n: 0, sessions: []*trSession{s1, s2}, opening: 0, state: trRunning}
	j.replayLost(s2)
	if j.over {
		t.Fatalf("replayLost fatally aborted the job even though peer session 1 already finished writing (outcome=%q)", j.outcome)
	}

	// Sanity check: when neither session finished writing, dropping the last session must still fail the job.
	s1.written.Store(false)
	j.replayLost(s2)
	if !j.over || j.outcome != "fatal error "+codeUpstreamFailed {
		t.Fatalf("expected fatal %s when no session finished writing, got over=%v outcome=%q", codeUpstreamFailed, j.over, j.outcome)
	}
}

// Dial failures from an earlier replay window that succeeded must not leak into later windows and mask their actual
// failure code.
func TestReplayWindowErrorDoesNotReusePreviousWindowError(t *testing.T) {
	trFast(t)
	srv, logs, _ := trLiveProxy(t, voicetest.Script{Sentences: trScript[:4]}, func(n int, w http.ResponseWriter, _ *http.Request) bool {
		switch {
		case n == 1:
			// Window 0, session 1: transient 503 while session 2 succeeds and completes window 0.
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		case n >= 3:
			// Window 1, all sessions: 401 forbidden (key revoked).
			w.WriteHeader(http.StatusUnauthorized)
			return true
		default:
			return false
		}
	})

	tc := replayStart(t, srv, 40, trScript[:4])
	tc.stream(voicetest.PCM(voicetest.Script{Sentences: trScript[:4]}, 13.4), 1000)
	tc.send(extwire.TranscriptionFrame{Type: extwire.TFEnd})

	frames := tc.done()
	defer func() {
		if t.Failed() {
			t.Logf("frames=%+v\nlogs:\n%s", frames, logs.String())
		}
	}()
	if len(trOfType(frames, extwire.TFWindow)) == 0 {
		t.Fatalf("expected window 0 to complete before window 1 failed")
	}
	errs := trOfType(frames, extwire.TFError)
	if len(errs) == 0 || !errs[0].Fatal {
		t.Fatalf("expected fatal error on window 1, got %+v", errs)
	}
	if errs[0].Code != codeUpstreamForbidden {
		t.Fatalf("window 1 reported error code %q, want %q (reused stale error from window 0)", errs[0].Code, codeUpstreamForbidden)
	}
}

// When continuous speech runs past rw.cap and an audio hole begins at or after rw.cap (inside the overrun
// window), replayCut must end the window at the hole start rather than cutting inside the missing span
// (which deadlocks trSession.write) or across a short hole.
func TestReplayHoleAtOrAfterCapDoesNotDeadlock(t *testing.T) {
	cases := []struct {
		name      string
		holeFrom  float64
		holeTo    float64
		endAt     float64
		wantCutAt float64
	}{
		{name: "long hole in overrun window", holeFrom: 2.6, holeTo: 10.0, endAt: 11.5, wantCutAt: 2.6},
		{name: "hole exactly at rw.cap", holeFrom: 2.0, holeTo: 10.0, endAt: 11.5, wantCutAt: 2.0},
		{name: "short hole shorter than window gap", holeFrom: 2.5, holeTo: 2.7, endAt: 4.5, wantCutAt: 2.5},
	}
	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			trFast(t)
			setVar(t, &trReplayWindow, 2*time.Second)
			setVar(t, &trReplayWindowMost, 5*time.Second)
			setVar(t, &trReplayOver, 2*time.Second)
			setVar(t, &trWindowGap, 500*time.Millisecond)

			lines := []voicetest.Line{
				{Start: 0.0, End: tcCase.holeFrom, Text: "First continuous stretch before the gap."},
				{Start: tcCase.holeTo, End: tcCase.endAt - 0.2, Text: "Second stretch after the gap."},
			}
			script := voicetest.Script{Sentences: lines}
			_, srv, logs, _ := trLive(t, script)

			tc := replayStart(t, srv, 40, lines)
			fullPCM := voicetest.PCM(script, tcCase.endAt)
			cutByte := int(trAt(tcCase.holeFrom) * 2)
			resumeByte := int(trAt(tcCase.holeTo) * 2)
			tc.stream(fullPCM[:cutByte], 1000)
			tc.send(extwire.TranscriptionFrame{Type: extwire.TFSeek, At: extwire.F(tcCase.holeTo)})
			tc.stream(fullPCM[resumeByte:], 1000)
			tc.send(extwire.TranscriptionFrame{Type: extwire.TFEnd})

			select {
			case <-tc.closed:
			case <-time.After(5 * time.Second):
				t.Fatalf("replay job deadlocked with hole [%.1f, %.1f)\nlogs:\n%s", tcCase.holeFrom, tcCase.holeTo, logs.String())
			}
			tc.mu.Lock()
			frames := append([]extwire.TranscriptionFrame(nil), tc.got...)
			tc.mu.Unlock()
			if len(trOfType(frames, extwire.TFDone)) != 1 {
				t.Fatalf("expected done frame, got frames=%+v\nlogs:\n%s", frames, logs.String())
			}
			ws := windowsCover(t, frames, tcCase.endAt)
			if len(ws) < 2 || *ws[0].To != tcCase.wantCutAt {
				t.Fatalf("first window ended at %.2f, want %.2f (windows: %s)", *ws[0].To, tcCase.wantCutAt, windowList(ws))
			}
		})
	}
}
