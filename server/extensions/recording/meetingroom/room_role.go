package meetingroom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// RoomRoleSend is the orchestrated role-message step ported from
// Recordings.roomRole. It computes the desired told marker, takes the per-room
// slot (so an ask/batch cannot interleave), renders the exact prompt and sends
// it with the deterministic role message id. The host persists Told/ToldN in
// meeting.json after a successful send; the returned marker count is what it
// writes.
type roomRoleSend struct {
	Told  string
	ToldN int
	MsgID string
	Sent  bool
}

// RoomRoleSend is the exported alias.
type RoomRoleSend = roomRoleSend

// SendRoomRole performs one role-tell attempt. feedOpen/reason describe the
// current speak availability; title is the resolved meeting title. A no-op
// (role off or marker unchanged) returns Sent=false with Busy=false. Busy=true
// means the per-room slot is held; the caller retries after its poll.
func (s *Service) SendRoomRole(ctx context.Context, id, title string, r roomBinding, feedOpen bool, reason string) (RoomRoleSend, bool, error) {
	if r.Attendance == RoleOff || r.Attendance == "" {
		return RoomRoleSend{Told: r.Told, ToldN: r.ToldN}, false, nil
	}
	told := RoomTold(r.Attendance, r.Told, reason, feedOpen)
	if r.Told == told {
		return RoomRoleSend{Told: told, ToldN: r.ToldN}, false, nil
	}
	release, _, ok := s.rooms.Take(id)
	if !ok {
		return RoomRoleSend{Told: told, ToldN: r.ToldN}, true, nil
	}
	defer release()

	_, why, _ := splitRoleTold(told)
	text := RenderRoomRole(RoomRoleView{
		Title:   title,
		Role:    r.Attendance,
		Why:     why,
		Changed: r.Told != "",
	})
	msgID := RoleMessageID(id, r.ToldN, told)
	if s.agents == nil {
		return RoomRoleSend{Told: told, ToldN: r.ToldN, MsgID: msgID}, false, ErrPortMissing
	}
	if err := s.agents.SendTurn(ctx, sendRequest{
		Machine:       r.Machine,
		Session:       r.Session,
		Text:          text,
		ClientMsgID:   msgID,
		MessageSource: "meeting",
		SourceTitle:   title,
	}); err != nil {
		s.rooms.PhotoFailed(msgID)
		return RoomRoleSend{Told: told, ToldN: r.ToldN, MsgID: msgID}, false, err
	}
	s.rooms.PhotoSent(msgID)
	return RoomRoleSend{Told: told, ToldN: r.ToldN + 1, MsgID: msgID, Sent: true}, false, nil
}

// CaptionAskID derives the deterministic UUID for a bot caption question,
// ported verbatim from meetingbot.captionAskID: SHA-256 of
// "persona-caption-ask:<recording>:<key>", version/variant bits set, first
// 16 bytes rendered as a UUID.
func CaptionAskID(recordingID, key string) string {
	sum := sha256.Sum256([]byte("persona-caption-ask:" + recordingID + ":" + key))
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// AddCaptionAsk registers a caption-named question through the same ask book
// and identical-question cooldown. It returns the ask and whether a new ask
// record was created (false for an idempotent replay or cooldown reuse).
func (s *Service) AddCaptionAsk(recordingID, key string, at float64, now time.Time) (*liveAsk, bool, error) {
	id := CaptionAskID(recordingID, key)
	a, err := ParseAsk(AskRequest{ID: id, RecordingID: recordingID, At: &at, Captions: true})
	if err != nil {
		return nil, false, err
	}
	got, _, created, err := s.asks.start(a, now)
	if err != nil {
		return nil, false, err
	}
	return got, created, nil
}
