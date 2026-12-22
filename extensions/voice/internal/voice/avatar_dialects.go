package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// How an avatar service is told to join a call's room and to leave it (docs/assistant/voice.md "Avatar"). Everything
// else (the audio, interrupts, playback events, the media) is the LiveKit avatar participant protocol, the same for
// every service; only starting and ending a session differ, and a dialect is that difference. v1 speaks `generic`;
// a hosted service gets its own small dialect here.

// avatarStart is what a dialect tells the service when a session starts.
type avatarStart struct {
	room          string // the room's name
	roomURL       string // the LiveKit server, as the service joins it
	token         string // the avatar's token for the room
	agentIdentity string // the extension's identity in the room: the avatar publishes on its behalf
	avatarID      string // the service's avatar; "" its default
	sampleRate    int    // the PCM the avatar is sent
	maxSide, fps  int    // the video asked for
}

// avatarDialect starts and ends an avatar session at its service. start returns the service's session id ("" when it
// gives none); end is best effort, as the extension removes the avatar from the room and deletes the room anyway.
// Neither puts the service's address or key in an error.
type avatarDialect interface {
	start(ctx context.Context, s avatarStart) (session string, err error)
	end(ctx context.Context, session string)
}

// newAvatarDialect is ep's dialect; client sends its requests.
func newAvatarDialect(ep AvatarEndpoint, client *http.Client) avatarDialect {
	switch ep.dialect {
	default: // validateAvatar takes no other
		return genericDialect{url: ep.url, key: ep.key, client: client}
	}
}

// genericDialect: POST <avatar_url> {room_name, url, token, agent_identity, avatar_id, audio, video} with the key as
// Authorization: Bearer, 2xx with an optional {"session_id"}; DELETE <avatar_url>/<session_id> ends it. The first three
// fields are what LiveKit's example avatar dispatcher (POST /launch) reads; it ignores the rest.
type genericDialect struct {
	url, key string
	client   *http.Client
}

// avatarHTTPError is a refused request, by its status only.
type avatarHTTPError struct{ status int }

func (e avatarHTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.status) }

// avatarRequestError says how a request to the avatar service or the room failed without its address (a dial
// error's text names the host and port).
func avatarRequestError(err error) error {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return errors.New("timed out")
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.As(err, new(*net.OpError)):
		return errors.New("could not connect")
	}
	return errors.New("request failed")
}

func (d genericDialect) start(ctx context.Context, s avatarStart) (string, error) {
	body := map[string]any{
		"room_name": s.room, "url": s.roomURL, "token": s.token, "agent_identity": s.agentIdentity,
		"audio": map[string]any{"sample_rate": s.sampleRate, "channels": 1},
		"video": map[string]any{"max_side": s.maxSide, "fps": s.fps, "codec": "h264"},
	}
	if s.avatarID != "" {
		body["avatar_id"] = s.avatarID
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(b))
	if err != nil {
		return "", errors.New("the address is not a request's")
	}
	req.Header.Set("Content-Type", "application/json")
	if d.key != "" {
		req.Header.Set("Authorization", "Bearer "+d.key)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return "", avatarRequestError(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", avatarHTTPError{status: resp.StatusCode}
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &out) // a body that is not JSON (LiveKit's example answers text) gives no session id
	if !voicePattern.MatchString(out.SessionID) {
		out.SessionID = ""
	}
	return out.SessionID, nil
}

func (d genericDialect) end(ctx context.Context, session string) {
	if session == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(d.url, "/")+"/"+url.PathEscape(session), nil)
	if err != nil {
		return
	}
	if d.key != "" {
		req.Header.Set("Authorization", "Bearer "+d.key)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}
