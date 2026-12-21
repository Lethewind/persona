package transcribeport

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Session is one long transcription stream. It mirrors the hub's job client:
// the extension sends binary PCM16 audio and JSON control frames, and reads
// text frames (ready/interim/sentence/...). A Session is not safe for
// concurrent readers; writes may be serialized by the caller.
type Session struct {
	conn *websocket.Conn
}

// Send writes a text control frame (start, seek, flush, reference, end).
func (s *Session) Send(ctx context.Context, frame wire.TranscriptionFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageText, raw)
}

// SendAudio writes one binary PCM16 audio frame (16 kHz mono).
func (s *Session) SendAudio(ctx context.Context, pcm []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageBinary, pcm)
}

// Read returns the next text frame. Binary frames are skipped: the provider
// protocol carries audio only toward the provider, never back. A text frame
// that is not JSON is an error.
func (s *Session) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	for {
		typ, raw, err := s.conn.Read(ctx)
		if err != nil {
			return wire.TranscriptionFrame{}, err
		}
		if typ != websocket.MessageText {
			continue
		}
		var frame wire.TranscriptionFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return frame, fmt.Errorf("transcribeport: a frame that is not JSON: %w", err)
		}
		return frame, nil
	}
}

// ReadMessage reads the next frame raw, preserving its message type. It is
// useful for tests and for callers that need to observe binary frames.
func (s *Session) ReadMessage(ctx context.Context) (websocket.MessageType, []byte, error) {
	return s.conn.Read(ctx)
}

// Close ends the stream gracefully and releases the host's upstream job. It is
// idempotent: a second close returns the websocket close error but does not
// panic.
func (s *Session) Close() error {
	return s.conn.Close(websocket.StatusNormalClosure, "")
}

// CloseNow force-closes the stream without a close handshake.
func (s *Session) CloseNow() error {
	return s.conn.CloseNow()
}
