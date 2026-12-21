package recording

// Wave C1a contract goldens for the phone -> hub audio WebSocket (docs/assistant/meeting-minutes.md
// "Audio from the phone"). The upcoming cutover delegates this socket per method and path; these tests freeze the
// current wire bytes, the 64 KiB binary-frame boundary and the end/ack/close ordering so a transport rewrite cannot
// silently change the protocol the shipped phones speak.
//
// Every wait here is a synchronous websocket read with a bounded context deadline; there is no time.Sleep.

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Raw-frame client: unlike testPhone it keeps the exact bytes the hub wrote, which the byte goldens compare.
type rawAudioPhone struct {
	t *testing.T
	c *websocket.Conn
}

func dialRawAudioPhone(t *testing.T, srv *httptest.Server, id string) *rawAudioPhone {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/recordings/"+id+"/audio", nil)
	if err != nil {
		t.Fatalf("dial audio socket %s: %v (resp=%v)", id, err, resp)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return &rawAudioPhone{t: t, c: c}
}

func (p *rawAudioPhone) writeText(v string) {
	p.t.Helper()
	if err := p.c.Write(context.Background(), websocket.MessageText, []byte(v)); err != nil {
		p.t.Fatalf("write text %q: %v", v, err)
	}
}

func (p *rawAudioPhone) writeBinary(b []byte) {
	p.t.Helper()
	if err := p.c.Write(context.Background(), websocket.MessageBinary, b); err != nil {
		p.t.Fatalf("write %d binary bytes: %v", len(b), err)
	}
}

// readRaw returns the next frame's type and raw bytes. A non-timeout read error is fatal; use readRawOrClose when
// the next event is the close.
func (p *rawAudioPhone) readRaw() (websocket.MessageType, []byte) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	typ, raw, err := p.c.Read(ctx)
	if err != nil {
		p.t.Fatalf("read frame: %v", err)
	}
	return typ, raw
}

// readClose blocks until the hub closes and returns its status code.
func (p *rawAudioPhone) readClose() websocket.StatusCode {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, err := p.c.Read(ctx)
	if err == nil {
		p.t.Fatal("expected the socket to close")
	}
	return websocket.CloseStatus(err)
}

// collectUntilClose reads every frame until the hub closes, returning the text frames in wire order and the close
// status. Each Read is event-driven with a bounded deadline; there is no sleeping.
func (p *rawAudioPhone) collectUntilClose() ([]string, websocket.StatusCode) {
	p.t.Helper()
	var text []string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		typ, raw, err := p.c.Read(ctx)
		cancel()
		if err != nil {
			return text, websocket.CloseStatus(err)
		}
		if typ == websocket.MessageText {
			text = append(text, string(raw))
		}
	}
}

// startFresh opens a fresh hub recording, sends start and returns the raw ready frame. The periodic ack ticker is
// stretched out so the only terminal frame under test is the explicit end ack.
func startFreshRaw(t *testing.T) (*hubFixture, *rawAudioPhone, []byte) {
	t.Helper()
	h := newHubFixture(t)
	recTimings(h.s, map[string]time.Duration{"audioAckEvery": time.Hour}, nil)
	h.hubUpload(meetingRec, 1, nil)
	p := dialRawAudioPhone(t, h.sockets, meetingRec)
	p.writeText(`{"type":"start","at":0}`)
	typ, raw := p.readRaw()
	if typ != websocket.MessageText {
		t.Fatalf("first frame type %v, want text", typ)
	}
	return h, p, raw
}

// The fresh-recording ready frame is a byte golden: encoding/json sorts the map keys, from/next render as 0 and an
// empty gap list renders [] rather than null.
func TestWaveC1aReadyFrameByteGolden(t *testing.T) {
	_, _, raw := startFreshRaw(t)
	const want = `{"from":0,"gaps":[],"next":0,"type":"ready"}`
	if got := string(raw); got != want {
		t.Fatalf("ready bytes changed:\n got: %s\nwant: %s", got, want)
	}
}

// A binary frame of exactly maxAudioFrame (64 KiB, even) is the largest accepted frame; the hub stores it and the
// explicit end still gets its ack and a normal 1000 close. The boundary is strict: len > maxAudioFrame rejects.
func TestWaveC1aAudioFrameSizeBoundary(t *testing.T) {
	// Exactly 64 KiB is accepted: prove it by completing the recording with end and receiving the terminal ack + 1000.
	_, p, ready := startFreshRaw(t)
	const wantReady = `{"from":0,"gaps":[],"next":0,"type":"ready"}`
	if string(ready) != wantReady {
		t.Fatalf("ready bytes changed: %s", ready)
	}
	p.writeBinary(make([]byte, maxAudioFrame)) // 65536 bytes = 32768 samples = 2.048 s of PCM16 mono
	p.writeText(`{"type":"end","at":3}`)

	frames, status := p.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("after a full 64 KiB frame + end, close status %v, want 1000; frames=%v", status, frames)
	}
	var sawEndAck, sawError bool
	for _, raw := range frames {
		if strings.Contains(raw, `"type":"error"`) {
			sawError = true
		}
		if raw == `{"at":3,"type":"ack"}` {
			sawEndAck = true
		}
	}
	if sawError {
		t.Fatalf("a 64 KiB frame was rejected; frames=%v", frames)
	}
	if !sawEndAck {
		t.Fatalf("no exact terminal end ack before the 1000 close; frames=%v", frames)
	}

	// One byte past the limit, and still even so the odd-length branch is not what fires: bad_frame + fatal + 1008.
	_, q, _ := startFreshRaw(t)
	q.writeBinary(make([]byte, maxAudioFrame+2)) // 65538 bytes, even, > 65536
	typ, errRaw := q.readRaw()
	if typ != websocket.MessageText {
		t.Fatalf("oversize reply type %v, want text", typ)
	}
	const wantErr = `{"code":"bad_frame","fatal":true,"type":"error"}`
	if string(errRaw) != wantErr {
		t.Fatalf("oversize error bytes:\n got: %s\nwant: %s", errRaw, wantErr)
	}
	if status := q.readClose(); status != websocket.StatusPolicyViolation {
		t.Fatalf("oversize close status %v, want 1008", status)
	}
}

// The end confirmation is an ack carrying the end timestamp and the socket then closes normally. This pins the
// termination contract as an ordered byte sequence without relying on the periodic ack timer.
func TestWaveC1aEndAckThenNormalClose(t *testing.T) {
	_, p, _ := startFreshRaw(t)
	p.writeText(`{"type":"end","at":2}`)
	frames, status := p.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("end close status %v, want 1000; frames=%v", status, frames)
	}
	if len(frames) != 1 || frames[0] != `{"at":2,"type":"ack"}` {
		t.Fatalf("expected the single terminal ack, got %v", frames)
	}
}
