package capturelive

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type wsClient struct {
	t    *testing.T
	conn *websocket.Conn
}

func dialWS(t *testing.T, s *Service, path string) *wsClient {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + path
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + testToken}},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &wsClient{t: t, conn: conn}
}

func (c *wsClient) writeText(v string) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageText, []byte(v)); err != nil {
		c.t.Fatalf("write text: %v", err)
	}
}

func (c *wsClient) writeBinary(b []byte) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageBinary, b); err != nil {
		c.t.Fatalf("write binary: %v", err)
	}
}

func (c *wsClient) readRaw() (websocket.MessageType, []byte) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	typ, raw, err := c.conn.Read(ctx)
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	return typ, raw
}

func (c *wsClient) readClose() websocket.StatusCode {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, err := c.conn.Read(ctx)
	if err == nil {
		c.t.Fatal("expected close")
	}
	return websocket.CloseStatus(err)
}

func (c *wsClient) collectUntilClose() ([]string, websocket.StatusCode) {
	c.t.Helper()
	var texts []string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		typ, raw, err := c.conn.Read(ctx)
		cancel()
		if err != nil {
			return texts, websocket.CloseStatus(err)
		}
		if typ == websocket.MessageText {
			texts = append(texts, string(raw))
		}
	}
}

// TestAudioWSReadyByteGolden pins the exact Wave C1a ready frame bytes.
func TestAudioWSReadyByteGolden(t *testing.T) {
	s, audio, _ := newTestService(t)
	c := dialWS(t, s, "/capture/audio/rec-golden")
	c.writeText(`{"type":"start","at":0}`)
	typ, raw := c.readRaw()
	if typ != websocket.MessageText {
		t.Fatalf("ready type %v", typ)
	}
	const want = `{"from":0,"gaps":[],"next":0,"type":"ready"}`
	if string(raw) != want {
		t.Fatalf("ready bytes:\n got %s\nwant %s", raw, want)
	}
	if audio == nil {
		t.Fatal("audio fake missing")
	}
}

// TestAudioWSFrameSizeBoundary mirrors the C1a 64 KiB boundary.
func TestAudioWSFrameSizeBoundary(t *testing.T) {
	s, audio, _ := newTestService(t)

	// Exactly 64 KiB accepted and terminal end ack + 1000.
	c := dialWS(t, s, "/capture/audio/rec-boundary")
	c.writeText(`{"type":"start"}`)
	if _, raw := c.readRaw(); string(raw) != `{"from":0,"gaps":[],"next":0,"type":"ready"}` {
		t.Fatalf("ready = %s", raw)
	}
	c.writeBinary(make([]byte, maxAudioFrame))
	c.writeText(`{"type":"end","at":3}`)
	frames, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("status %v want 1000 frames=%v", status, frames)
	}
	var sawEndAck bool
	for _, f := range frames {
		if f == `{"at":3,"type":"ack"}` {
			sawEndAck = true
		}
		if strings.Contains(f, `"type":"error"`) {
			t.Fatalf("64KiB frame rejected: %v", frames)
		}
	}
	if !sawEndAck {
		t.Fatalf("missing terminal end ack: %v", frames)
	}
	if audio.lenBytes("rec-boundary") != maxAudioFrame {
		t.Fatalf("persisted bytes = %d", audio.lenBytes("rec-boundary"))
	}

	// One frame past the limit: bad_frame fatal then 1008.
	q := dialWS(t, s, "/capture/audio/rec-oversize")
	q.writeText(`{"type":"start"}`)
	_, _ = q.readRaw()
	q.writeBinary(make([]byte, maxAudioFrame+2))
	typ, errRaw := q.readRaw()
	if typ != websocket.MessageText {
		t.Fatalf("error type %v", typ)
	}
	const wantErr = `{"code":"bad_frame","fatal":true,"type":"error"}`
	if string(errRaw) != wantErr {
		t.Fatalf("oversize error:\n got %s\nwant %s", errRaw, wantErr)
	}
	if st := q.readClose(); st != websocket.StatusPolicyViolation {
		t.Fatalf("close status %v want 1008", st)
	}
}

// TestAudioWSOddLengthRejected verifies whole-sample validation.
func TestAudioWSOddLengthRejected(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialWS(t, s, "/capture/audio/rec-odd")
	c.writeText(`{"type":"start"}`)
	_, _ = c.readRaw()
	c.writeBinary([]byte{1, 2, 3})
	_, raw := c.readRaw()
	if string(raw) != `{"code":"bad_frame","fatal":true,"type":"error"}` {
		t.Fatalf("odd error = %s", raw)
	}
	if st := c.readClose(); st != websocket.StatusPolicyViolation {
		t.Fatalf("status %v", st)
	}
}

// TestAudioWSEndAckExact pins the single terminal ack when no audio sent.
func TestAudioWSEndAckExact(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialWS(t, s, "/capture/audio/rec-end")
	c.writeText(`{"type":"start"}`)
	_, _ = c.readRaw()
	c.writeText(`{"type":"end","at":2}`)
	frames, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("status %v", status)
	}
	if len(frames) != 1 || frames[0] != `{"at":2,"type":"ack"}` {
		t.Fatalf("frames = %v", frames)
	}
}

// TestAudioWSWriteFailureNoForgedAck proves a failed persistence write does not
// produce an ack; it emits a fatal error and closes.
func TestAudioWSWriteFailureNoForgedAck(t *testing.T) {
	s, audio, _ := newTestService(t)
	audio.appendErr = newWireError(http.StatusConflict, codeFinal, "final pass started")
	c := dialWS(t, s, "/capture/audio/rec-fail")
	c.writeText(`{"type":"start"}`)
	_, _ = c.readRaw()
	c.writeBinary([]byte{1, 0, 2, 0})
	// The next frame must be the fatal error, never an ack.
	_, raw := c.readRaw()
	if !strings.Contains(string(raw), `"type":"error"`) || !strings.Contains(string(raw), `"code":"final"`) {
		t.Fatalf("expected final error, got %s", raw)
	}
	if st := c.readClose(); st != websocket.StatusPolicyViolation {
		t.Fatalf("close status %v", st)
	}
}

// TestAudioWSResumeFromState verifies the ready from offset reflects held
// samples.
func TestAudioWSResumeFromState(t *testing.T) {
	s, audio, _ := newTestService(t)
	// Seed 6400 bytes = 3200 samples = 0.2s at offset 0.
	audio.data["rec-resume"] = map[int64][]byte{0: make([]byte, 6400)}
	c := dialWS(t, s, "/capture/audio/rec-resume")
	c.writeText(`{"type":"start"}`)
	_, raw := c.readRaw()
	if !strings.Contains(string(raw), `"from":0.2`) {
		t.Fatalf("ready should resume at 0.2s (3200/16000): %s", raw)
	}
}

// TestAudioWSAuthRequired covers the WS bearer check.
func TestAudioWSAuthRequired(t *testing.T) {
	s, _, _ := newTestService(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/audio/rec-x"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, url, nil)
	if err == nil {
		t.Fatalf("expected dial rejection without token, resp=%v", resp)
	}
}
