package voice

import (
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Without playout reports (an older app) playEnd is the estimate added up from the audio's length, as before.
func TestPlayoutWithoutReportsKeepsTheEstimate(t *testing.T) {
	now := time.Unix(1000, 0)
	var p pacing
	p.begin(now)
	p.played(now, pcmBytes(2*time.Second, 24000), 24000)
	if want := now.Add(2 * time.Second); !p.playEnd.Equal(want) || !p.est.Equal(want) {
		t.Fatalf("playEnd %v est %v, want %v", p.playEnd, p.est, want)
	}
	if p.out.told || p.out.sent != 2*time.Second {
		t.Fatalf("out = %+v", p.out)
	}
}

// A report of the current reply moves playEnd to when what the app has not played yet plays out: later than the
// estimate when the app buffered, but never past est + playoutSlack, and earlier when it played everything.
func TestPlayoutReportMovesPlayEnd(t *testing.T) {
	now := time.Unix(1000, 0)
	var p pacing
	p.begin(now)
	id := p.out.id
	p.played(now, pcmBytes(6*time.Second, 16000), 16000) // arrives at once, 10x faster than it plays

	// 3 s later the app's jitter buffer has played only 1 s: 5 s are left, 2 s past the estimate.
	at := now.Add(3 * time.Second)
	p.report(at, id, time.Second)
	if want := at.Add(5 * time.Second); !p.playEnd.Equal(want) {
		t.Fatalf("playEnd = %v, want %v", p.playEnd, want)
	}
	// A report that says it played nothing at 9 s is bounded: est (6 s) + playoutSlack.
	p.report(now.Add(9*time.Second), id, 0)
	if want := now.Add(6*time.Second + playoutSlack); !p.playEnd.Equal(want) {
		t.Fatalf("bounded playEnd = %v, want %v", p.playEnd, want)
	}
	if p.out.heard != time.Second {
		t.Fatalf("heard went back to %v", p.out.heard)
	}
	// All of it played (more than was sent is clamped): it ended now.
	end := now.Add(4 * time.Second)
	p.report(end, id, 9*time.Second)
	if !p.playEnd.Equal(end) || p.out.heard != 6*time.Second {
		t.Fatalf("playEnd %v heard %v, want %v and 6s", p.playEnd, p.out.heard, end)
	}
	// The next piece of speech goes on from there.
	p.played(end, pcmBytes(time.Second, 16000), 16000)
	if want := end.Add(time.Second); !p.playEnd.Equal(want) {
		t.Fatalf("after the next piece playEnd = %v, want %v", p.playEnd, want)
	}
}

// Another reply's report, a zero id or a negative position change nothing; a cut reply's says only what was heard.
func TestPlayoutReportOfAnotherOrCutReply(t *testing.T) {
	now := time.Unix(1000, 0)
	var p pacing
	p.begin(now)
	old := p.out.id
	p.played(now, pcmBytes(time.Second, 16000), 16000)
	p.begin(now)
	id := p.out.id
	if id != old+1 {
		t.Fatalf("ids %d then %d", old, id)
	}
	p.played(now, pcmBytes(2*time.Second, 16000), 16000)
	before := p.playEnd
	for _, r := range []struct {
		id     int
		played time.Duration
	}{{old, 0}, {0, 0}, {id + 1, 0}, {id, -time.Second}} {
		p.report(now.Add(time.Second), r.id, r.played)
		if !p.playEnd.Equal(before) || p.out.told {
			t.Fatalf("report %+v moved playEnd to %v (told %v)", r, p.playEnd, p.out.told)
		}
	}
	p.out.cut = true // clearApp
	p.playEnd = now  // the app dropped what it had not played
	p.report(now.Add(time.Second), id, 700*time.Millisecond)
	if !p.playEnd.Equal(now) || !p.out.told || p.out.heard != 700*time.Millisecond {
		t.Fatalf("cut reply: playEnd %v out %+v", p.playEnd, p.out)
	}
	if p.begin(now); p.out.cut || p.out.told || p.out.sent != 0 {
		t.Fatalf("begin kept the last reply's state: %+v", p.out)
	}
}

// End to end: reply frames carry the reply's id, the ready frame lists playout, and what the app reports it played
// before an interrupt is what the call's log says the user heard of the cut reply.
func TestPlayoutReportBeforeInterrupt(t *testing.T) {
	hub := agentHub(t)
	chunk := pcmChunkB64(12288) // 384 ms at 16 kHz
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] != "session.start" {
			return
		}
		u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		u.send(c, replyLifecycleEvent("r1", "response.created"))
		u.send(c, map[string]any{"type": "session.output_audio.delta", "delta": chunk})
		u.send(c, map[string]any{"type": "session.output_audio.delta", "delta": chunk})
	})
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	logs := captureLog(t, pl)
	a := dialApp(t, pl, boundStart("a1", nil))
	ready := a.until(ofType("ready"))
	feats, _ := ready["features"].([]any)
	if len(feats) == 0 || feats[len(feats)-1] != "playout" {
		t.Fatalf("ready features = %v, want playout", feats)
	}
	start := a.until(ofType("reply"))
	if start["state"] != replyStart || start["id"] != float64(1) {
		t.Fatalf("reply frame = %v, want start with id 1", start)
	}
	for range 2 {
		select {
		case <-a.audio:
		case <-time.After(10 * time.Second):
			t.Fatal("no audio")
		}
	}
	a.send(map[string]any{"type": "playout", "reply_id": 1, "played_ms": 250})
	a.send(map[string]any{"type": "interrupt"})
	a.until(ofType("clear"))
	end := a.until(ofType("reply"))
	if end["state"] != replyEnd || end["id"] != float64(1) {
		t.Fatalf("reply frame = %v, want end with id 1", end)
	}
	logs.wait("interrupt: reply 1 heard 250ms of 768ms sent")
}

// A reply that begins while the one before it still plays: the app reports none of the new one heard until the old one
// has played out, so playEnd keeps what is left of the old one ahead of the new one's audio, not only the new one's.
func TestPlayoutReportKeepsThePreviousReplyAtRollover(t *testing.T) {
	now := time.Unix(1000, 0)
	var p pacing
	p.begin(now)
	p.played(now, pcmBytes(4*time.Second, 16000), 16000) // the first reply: 4 s, all in at once
	next := now.Add(time.Second)
	p.begin(next) // 3 s of it still to play
	p.played(next, pcmBytes(2*time.Second, 16000), 16000)
	at := next.Add(500 * time.Millisecond)
	p.report(at, p.out.id, 0)
	if want := at.Add(2500*time.Millisecond + 2*time.Second); !p.playEnd.Equal(want) {
		t.Fatalf("playEnd = %v, want %v (old reply's 2.5 s left, then the new 2 s)", p.playEnd, want)
	}
	// Once any of the new reply was heard, the old one is over: only the new one's rest counts.
	done := now.Add(4500 * time.Millisecond)
	p.report(done, p.out.id, 500*time.Millisecond)
	if want := done.Add(1500 * time.Millisecond); !p.playEnd.Equal(want) {
		t.Fatalf("playEnd = %v, want %v", p.playEnd, want)
	}
}

// Speech the app drops (a cut, a hold, a lost upstream) re-anchors the estimate as well, so a later reply's report is
// bounded from its own audio, not from the dropped reply's.
func TestPlayoutDropReanchorsTheEstimate(t *testing.T) {
	now := time.Unix(1000, 0)
	var p pacing
	p.begin(now)
	p.played(now, pcmBytes(20*time.Second, 16000), 16000) // a long reply, cut a second in
	cut := now.Add(time.Second)
	p.drop(cut)
	if !p.playEnd.Equal(cut) || !p.est.Equal(cut) || !p.out.cut {
		t.Fatalf("after drop: playEnd %v est %v cut %v", p.playEnd, p.est, p.out.cut)
	}
	next := cut.Add(time.Second)
	p.begin(next)
	p.played(next, pcmBytes(time.Second, 16000), 16000)
	p.report(next, p.out.id, 0) // an app that claims it played nothing for long is bounded by this reply's estimate
	p.report(next.Add(9*time.Second), p.out.id, 0)
	if want := next.Add(time.Second + playoutSlack); !p.playEnd.Equal(want) {
		t.Fatalf("bounded playEnd = %v, want %v", p.playEnd, want)
	}
}
