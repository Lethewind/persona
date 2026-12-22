package capturelive

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// dialFeed opens the capture feed with the bearer token.
func dialFeed(t *testing.T, s *Service, id string) *wsClient {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/" + id + "/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + testToken}},
	})
	if err != nil {
		t.Fatalf("dial feed: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &wsClient{t: t, conn: conn}
}

func readFeedEvent(t *testing.T, c *wsClient) feedEvent {
	t.Helper()
	_, raw := c.readRaw()
	var ev feedEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatalf("decode event %q: %v", raw, err)
	}
	return ev
}

// TestFeedReadyAndEndFlush verifies the OpenFeed frame protocol: ready on
// connect, start accepted, end flushes final line + ack and closes 1000.
func TestFeedReadyAndEndFlush(t *testing.T) {
	s, _, _ := newTestService(t)
	// Seed a live line through the projection.
	s.recMu.Lock()
	st := s.getLocked("rec-feed", true, time.Now().UTC())
	st.live = []liveSegment{{Start: 1, End: 2, Text: "final"}}
	st.liveNext = 1
	s.recMu.Unlock()

	c := dialFeed(t, s, "rec-feed")
	ready := readFeedEvent(t, c)
	if ready.Type != "ready" || ready.Next != 1 {
		t.Fatalf("ready = %+v", ready)
	}
	c.writeText(`{"type":"start"}`)
	c.writeText(`{"type":"end","at":2.5}`)
	texts, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("feed close status %v texts=%v", status, texts)
	}
	var sawLine, sawAck bool
	for _, raw := range texts {
		var ev feedEvent
		_ = json.Unmarshal([]byte(raw), &ev)
		if ev.Type == "line" && ev.Text == "final" {
			sawLine = true
		}
		if ev.Type == "ack" && ev.At == 2.5 {
			sawAck = true
		}
	}
	if !sawLine || !sawAck {
		t.Fatalf("missing flush line/ack: %v", texts)
	}
}

// TestFeedBinaryAudioPersistsAndAcks verifies feed Audio() binary frames go
// through AudioStore and get an ack after durable sync.
func TestFeedBinaryAudioPersistsAndAcks(t *testing.T) {
	s, audio, _ := newTestService(t)
	c := dialFeed(t, s, "rec-audio")
	ready := readFeedEvent(t, c)
	if ready.Type != "ready" {
		t.Fatalf("ready %+v", ready)
	}
	pcm := []byte{1, 0, 2, 0, 3, 0}
	c.writeBinary(pcm)
	ev := readFeedEvent(t, c)
	if ev.Type != "ack" || ev.At != float64(len(pcm)/2)/audioRate {
		t.Fatalf("ack = %+v", ev)
	}
	if audio.lenBytes("rec-audio") != len(pcm) {
		t.Fatalf("audio not persisted: %d bytes", audio.lenBytes("rec-audio"))
	}
}

// TestFeedResumeContinuesAtConfirmedSampleOffset reproduces the reconnect
// defect: ready advertises N samples and the Core client resumes there, so the
// server's first binary append and ack must also use N, not zero.
func TestFeedResumeContinuesAtConfirmedSampleOffset(t *testing.T) {
	s, audio, _ := newTestService(t)
	const resumeSamples = int64(16000)
	if _, err := audio.Append(context.Background(), "rec-resume", 0, make([]byte, resumeSamples*2)); err != nil {
		t.Fatalf("seed audio: %v", err)
	}

	c := dialFeed(t, s, "rec-resume")
	ready := readFeedEvent(t, c)
	wantFrom := float64(resumeSamples) / audioRate
	if ready.Type != "ready" || ready.From != wantFrom {
		t.Fatalf("ready = %+v, want type=ready from=%v", ready, wantFrom)
	}

	pcm := []byte{1, 0, 2, 0, 3, 0}
	c.writeBinary(pcm)
	ack := readFeedEvent(t, c)
	wantPos := resumeSamples + int64(len(pcm)/2)
	if ack.Type != "ack" || ack.At != float64(wantPos)/audioRate {
		t.Fatalf("ack = %+v, want type=ack at=%v", ack, float64(wantPos)/audioRate)
	}
	call, ok := audio.lastAppend("rec-resume")
	if !ok {
		t.Fatal("no audio append recorded")
	}
	if call.from != resumeSamples {
		t.Fatalf("append from = %d, want resume offset %d", call.from, resumeSamples)
	}
	if len(call.pcm) != len(pcm) {
		t.Fatalf("append pcm bytes = %d, want %d", len(call.pcm), len(pcm))
	}
}

// TestFeedBadAudioFrameCloses1008 verifies odd/oversize binary on the feed.
func TestFeedBadAudioFrameCloses1008(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialFeed(t, s, "rec-bad")
	_ = readFeedEvent(t, c)
	c.writeBinary(make([]byte, maxAudioFrame+2))
	ev := readFeedEvent(t, c)
	if ev.Type != "error" || ev.Code != codeBadFrame || !ev.Fatal {
		t.Fatalf("error event = %+v", ev)
	}
	if st := c.readClose(); st != websocket.StatusPolicyViolation {
		t.Fatalf("status %v want 1008", st)
	}
}

// TestFeedRequiresAuth verifies unauthenticated feed dial is rejected.
func TestFeedRequiresAuth(t *testing.T) {
	s, _, _ := newTestService(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/r/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := websocket.Dial(ctx, url, nil); err == nil {
		t.Fatal("unauthenticated feed dial succeeded")
	}
}

// TestFeedQuiesceRefuses verifies BeginQuiesce closes new feed admission with
// 503 at the HTTP upgrade stage.
func TestFeedQuiesceRefuses(t *testing.T) {
	s, _, _ := newTestService(t)
	s.BeginQuiesce()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/r/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + testToken}},
	})
	if err == nil {
		t.Fatal("quiescing feed dial succeeded")
	}
	if resp != nil && resp.StatusCode != 503 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestFeedControlFramesDoNotCrash covers seek/role/speaking/can_speak.
func TestFeedControlFramesDoNotCrash(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialFeed(t, s, "rec-ctrl")
	_ = readFeedEvent(t, c)
	for _, frame := range []string{
		`{"type":"start"}`,
		`{"type":"seek","at":3.5}`,
		`{"type":"role","at":4,"attendance":"participant"}`,
		`{"type":"speaking","at":5,"on":true,"text":"answer"}`,
		`{"type":"can_speak","on":true}`,
		`{"type":"speak_unavailable","reason":"realtime_refused"}`,
	} {
		c.writeText(frame)
	}
	c.writeText(`{"type":"end","at":6}`)
	_, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("status %v", status)
	}
}
