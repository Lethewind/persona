package recording

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func makeTinyArtifactPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func artifactSendsOf(r *roomFixture) []map[string]any {
	var out []map[string]any
	for _, m := range r.sentOnce() {
		if id, _ := m["client_msg_id"].(string); strings.HasPrefix(id, "artifact-") {
			out = append(out, m)
		}
	}
	return out
}

// Shared meeting artifacts (magic-share docs and chat images) kick the room feeder promptly,
// deliver on arrival, coalesce rapid repeat content updates within ArtifactRoomCoalesceWindow,
// and deliver again once the coalesce window elapses.
func TestRoomArtifactsDeliveredOnArriveAndUpdate(t *testing.T) {
	r := newRoomFixture(t)
	r.roomUp(meetingRec, recordingwire.AttendanceParticipant)

	capPort := r.s.Capture()
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. Magic-share doc arrives with title + URL + initial text and kicks the room promptly.
	r.forgetLook(meetingRec)
	art, material, err := capPort.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:       "share:s1",
		Kind:     recordingwire.ArtifactDoc,
		Source:   recordingwire.ArtifactSourceMagicShare,
		At:       120,
		SharedAt: now,
		Sharer:   "Alex",
		ShareID:  "s1",
		Title:    "Q3 Architecture Review",
		URL:      "https://docs.example.com/docx/arch001",
		Content:  "Section 1: move ingestion to streaming.",
	})
	if err != nil || !material || art.N != 1 {
		t.Fatalf("UpsertArtifact(1): art=%+v material=%v err=%v", art, material, err)
	}
	if at, ok := r.lookDue(meetingRec); !ok || at.After(time.Now().Add(time.Minute)) {
		t.Fatalf("material artifact upsert did not kick the room feeder promptly: at=%v ok=%v", at, ok)
	}

	r.look(meetingRec)
	sends := artifactSendsOf(r)
	if len(sends) != 1 {
		t.Fatalf("expected 1 artifact room message for v1, got %d: %+v", len(sends), sends)
	}
	wantV1 := "artifact-" + meetingRec + "-1-v1"
	if sends[0]["client_msg_id"] != wantV1 {
		t.Fatalf("client_msg_id = %v, want %s", sends[0]["client_msg_id"], wantV1)
	}
	text1, _ := sends[0]["text"].(string)
	if !strings.Contains(text1, "Q3 Architecture Review") || !strings.Contains(text1, "Section 1: move ingestion to streaming.") {
		t.Fatalf("artifact v1 message missing content:\n%s", text1)
	}

	// Second look with no update sends nothing more.
	r.look(meetingRec)
	if got := artifactSendsOf(r); len(got) != 1 {
		t.Fatalf("unexpected duplicate artifact delivery: %+v", got)
	}

	// 2a. Rapid content updates within ArtifactRoomCoalesceWindow update stored content
	// (readable via meeting_artifacts) without spawning an immediate second room turn, schedule the next
	// look no later than the coalesce window's end, merge multiple edits inside the window, and deliver
	// the newest version once the window elapses.
	prevCoalesce := writers.ArtifactRoomCoalesceWindow
	writers.ArtifactRoomCoalesceWindow = 120 * time.Millisecond
	t.Cleanup(func() { writers.ArtifactRoomCoalesceWindow = prevCoalesce })

	// Reset LastRoomQueuedAt via an uncoalesced window first by waiting briefly past v1's LastRoomQueuedAt?
	// v1 was just queued right now, so v2 lands inside the 120 ms coalesce window.
	_, material, err = capPort.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:      "share:s1",
		Kind:    recordingwire.ArtifactDoc,
		Source:  recordingwire.ArtifactSourceMagicShare,
		ShareID: "s1",
		Content: "Section 1: move ingestion to streaming.\nSection 1b: interim edit.",
	})
	if err != nil || !material {
		t.Fatalf("UpsertArtifact(v2 coalesced): material=%v err=%v", material, err)
	}
	t0 := time.Now()
	nextLook := r.look(meetingRec)
	if got := artifactSendsOf(r); len(got) != 1 {
		t.Fatalf("rapid repeat update should coalesce within window, got %d sends", len(got))
	}
	if nextLook.IsZero() || nextLook.After(t0.Add(writers.ArtifactRoomCoalesceWindow+50*time.Millisecond)) {
		t.Fatalf("nextLook = %v (in %v), want scheduled no later than coalesce window end (%v)", nextLook, nextLook.Sub(t0), writers.ArtifactRoomCoalesceWindow)
	}
	if full := r.s.RoomToolCall(ctx, meetingRec, toolMeetingArtifacts, json.RawMessage(`{"n":1}`)); !strings.Contains(full.Content[0].Text, "interim edit") {
		t.Fatalf("stored content did not update during coalesce window: %+v", full)
	}

	// A third edit inside the same window merges into the pending delivery.
	_, material, err = capPort.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:      "share:s1",
		Kind:    recordingwire.ArtifactDoc,
		Source:  recordingwire.ArtifactSourceMagicShare,
		ShareID: "s1",
		Content: "Section 1: move ingestion to streaming.\nSection 1c: merged edit.",
	})
	if err != nil || !material {
		t.Fatalf("UpsertArtifact(v3 coalesced): material=%v err=%v", material, err)
	}

	// 2b. Once the real coalesce window elapses with NO further edit, the coalesced update MUST deliver once.
	waitTimer := time.NewTimer(writers.ArtifactRoomCoalesceWindow + 40*time.Millisecond)
	<-waitTimer.C
	r.look(meetingRec)
	sends = artifactSendsOf(r)
	wantV3 := "artifact-" + meetingRec + "-1-v3"
	if len(sends) != 2 || sends[1]["client_msg_id"] != wantV3 {
		t.Fatalf("expected coalesced %s delivery once window elapsed, got %+v", wantV3, sends)
	}
	text2, _ := sends[1]["text"].(string)
	if !strings.Contains(text2, "Section 1c: merged edit.") {
		t.Fatalf("artifact v3 message missing merged coalesced text:\n%s", text2)
	}
	// A further look sends nothing more.
	r.look(meetingRec)
	if got := artifactSendsOf(r); len(got) != 2 {
		t.Fatalf("unexpected duplicate delivery after coalesce window: %+v", got)
	}

	// 2c. A subsequent material update after the window delivers cleanly as v4.
	writers.ArtifactRoomCoalesceWindow = 0
	_, material, err = capPort.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:      "share:s1",
		Kind:    recordingwire.ArtifactDoc,
		Source:  recordingwire.ArtifactSourceMagicShare,
		ShareID: "s1",
		Content: "Section 1: move ingestion to streaming.\nSection 2: cutover Friday.",
	})
	if err != nil || !material {
		t.Fatalf("UpsertArtifact(v4): material=%v err=%v", material, err)
	}
	r.look(meetingRec)
	sends = artifactSendsOf(r)
	wantV4 := "artifact-" + meetingRec + "-1-v4"
	if len(sends) != 3 || sends[2]["client_msg_id"] != wantV4 {
		t.Fatalf("expected %s delivery, got %+v", wantV4, sends)
	}
	text3, _ := sends[2]["text"].(string)
	if !strings.Contains(text3, "Section 2: cutover Friday.") {
		t.Fatalf("artifact v4 message missing updated text:\n%s", text3)
	}

	// 3. Chat image artifact delivers with image attachment.
	_, material, err = capPort.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:        "chat_img:m1:k1",
		Kind:      recordingwire.ArtifactImage,
		Source:    recordingwire.ArtifactSourceChat,
		At:        180,
		SharedAt:  now.Add(time.Minute),
		Sharer:    "Bo",
		Title:     "Latency Graph",
		ImageData: makeTinyArtifactPNG(t),
	})
	if err != nil || !material {
		t.Fatalf("UpsertArtifact(image): material=%v err=%v", material, err)
	}
	r.look(meetingRec)
	sends = artifactSendsOf(r)
	wantImg := "artifact-" + meetingRec + "-2-v1"
	if len(sends) != 4 || sends[3]["client_msg_id"] != wantImg {
		t.Fatalf("expected %s delivery, got %+v", wantImg, sends)
	}
	if imgs, _ := sends[3]["images"].([]any); len(imgs) != 1 {
		t.Fatalf("expected 1 image attachment on chat image artifact, got %#v", sends[3]["images"])
	}
}

// Two meetings sharing artifacts with the same number and version must use distinct client_msg_id values so
// the hub's global send_once ledger (sent_messages keyed by client_msg_id) never suppresses the second
// meeting's delivery and roomState.photoTries never leaks retry counts across recordings.
func TestRoomArtifactsClientMsgIDScopedByRecording(t *testing.T) {
	const recB = "22222222-2222-4222-8222-222222222222"
	r := newRoomFixture(t)
	sidA := r.roomUp(meetingRec, recordingwire.AttendanceParticipant)
	sidB := r.roomUp(recB, recordingwire.AttendanceParticipant)

	delivered := map[string]bool{}
	failSession := map[string]bool{}
	r.f.answerNode(DeviceSessionSendOnce, func(_ string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		msgID, _ := a["client_msg_id"].(string)
		sid, _ := a["session_id"].(string)
		if delivered[msgID] {
			// Mirrors hub.sendOnce -> DB.ClaimSend returning sendDelivered on duplicate client_msg_id.
			return map[string]any{}, nil
		}
		if failSession[sid] {
			return map[string]any{}, errMeetingTest
		}
		delivered[msgID] = true
		r.f.sentOnce = append(r.f.sentOnce, a)
		return map[string]any{}, nil
	})

	capPort := r.s.Capture()
	ctx := context.Background()
	now := time.Now().UTC()

	for _, rec := range []struct {
		id, title string
	}{
		{meetingRec, "Meeting A Spec"},
		{recB, "Meeting B Spec"},
	} {
		if _, material, err := capPort.UpsertArtifact(ctx, rec.id, recordingwire.ArtifactUpsert{
			ID:       "share:s1",
			Kind:     recordingwire.ArtifactDoc,
			Source:   recordingwire.ArtifactSourceMagicShare,
			At:       60,
			SharedAt: now,
			ShareID:  "s1",
			Title:    rec.title,
			URL:      "https://docs.example.com/docx/" + rec.id,
			Content:  "Content for " + rec.title,
		}); err != nil || !material {
			t.Fatalf("UpsertArtifact(%s): material=%v err=%v", rec.id, material, err)
		}
	}

	r.look(meetingRec)
	r.look(recB)
	sends := artifactSendsOf(r)
	if len(sends) != 2 {
		t.Fatalf("expected both meetings to deliver artifact 1 v1, got %d sends: %+v", len(sends), sends)
	}
	if sends[0]["session_id"] != sidA || sends[1]["session_id"] != sidB {
		t.Fatalf("sessions = [%v, %v], want [%s, %s]", sends[0]["session_id"], sends[1]["session_id"], sidA, sidB)
	}
	if sends[0]["client_msg_id"] == sends[1]["client_msg_id"] {
		t.Fatalf("meetings collided on client_msg_id %v", sends[0]["client_msg_id"])
	}

	// Exhaust retry budget for artifact 2 v1 on meeting A, then verify meeting B's artifact 2 v1 has
	// independent retry tracking and its success does not clear meeting A's exhausted count.
	for _, rec := range []string{meetingRec, recB} {
		if _, material, err := capPort.UpsertArtifact(ctx, rec, recordingwire.ArtifactUpsert{
			ID:       "share:s2",
			Kind:     recordingwire.ArtifactDoc,
			Source:   recordingwire.ArtifactSourceMagicShare,
			At:       120,
			SharedAt: now.Add(time.Minute),
			ShareID:  "s2",
			Title:    "Second Doc",
			URL:      "https://docs.example.com/docx/second-" + rec,
			Content:  "Second content",
		}); err != nil || !material {
			t.Fatalf("UpsertArtifact(s2, %s): material=%v err=%v", rec, material, err)
		}
	}
	failSession[sidA] = true
	for range photoSendTries {
		r.look(meetingRec)
	}
	msgA2 := "artifact-" + meetingRec + "-2-v1"
	msgB2 := "artifact-" + recB + "-2-v1"
	if got := r.s.room.photoTriesOf(msgA2); got != photoSendTries {
		t.Fatalf("meeting A tries(%s) = %d, want %d", msgA2, got, photoSendTries)
	}
	if got := r.s.room.photoTriesOf(msgB2); got != 0 {
		t.Fatalf("meeting B inherited meeting A's tries(%s) = %d, want 0", msgB2, got)
	}
	r.look(recB)
	if got := r.s.room.photoTriesOf(msgA2); got != photoSendTries {
		t.Fatalf("meeting B delivery cleared meeting A tries(%s) = %d, want %d", msgA2, got, photoSendTries)
	}
}

// Recording UUIDs are case-insensitive; roomArtifacts must canonicalize the recording ID in
// client_msg_id so kicks with uppercase and lowercase UUIDs share send_once deduplication and
// retry counters.
func TestRoomArtifactsClientMsgIDCanonicalizesRecordingID(t *testing.T) {
	const recHex = "abcdef12-3456-4789-abcd-ef0123456789"
	r := newRoomFixture(t)
	sid := r.roomUp(recHex, recordingwire.AttendanceParticipant)

	var seenIDs []string
	fail := false
	r.f.answerNode(DeviceSessionSendOnce, func(_ string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		msgID, _ := a["client_msg_id"].(string)
		if strings.HasPrefix(msgID, "artifact-") {
			seenIDs = append(seenIDs, msgID)
		}
		if fail && a["session_id"] == sid {
			return map[string]any{}, errMeetingTest
		}
		r.f.sentOnce = append(r.f.sentOnce, a)
		return map[string]any{}, nil
	})

	capPort := r.s.Capture()
	ctx := context.Background()
	now := time.Now().UTC()

	if _, material, err := capPort.UpsertArtifact(ctx, recHex, recordingwire.ArtifactUpsert{
		ID:       "share:s1",
		Kind:     recordingwire.ArtifactDoc,
		Source:   recordingwire.ArtifactSourceMagicShare,
		At:       60,
		SharedAt: now,
		ShareID:  "s1",
		Title:    "Case Test Doc",
		URL:      "https://docs.example.com/docx/case-test",
		Content:  "Initial content",
	}); err != nil || !material {
		t.Fatalf("UpsertArtifact(1): material=%v err=%v", material, err)
	}

	// Kicking with uppercase UUID must emit the canonical lowercase client_msg_id.
	r.look(strings.ToUpper(recHex))
	wantV1 := "artifact-" + recHex + "-1-v1"
	sends := artifactSendsOf(r)
	if len(sends) != 1 || sends[0]["client_msg_id"] != wantV1 {
		t.Fatalf("uppercase look sends = %+v, want single send with client_msg_id %s", sends, wantV1)
	}

	// Alternating uppercase and lowercase kicks on retries must share the same canonical key.
	if _, material, err := capPort.UpsertArtifact(ctx, recHex, recordingwire.ArtifactUpsert{
		ID:       "share:s2",
		Kind:     recordingwire.ArtifactDoc,
		Source:   recordingwire.ArtifactSourceMagicShare,
		At:       120,
		SharedAt: now.Add(time.Minute),
		ShareID:  "s2",
		Title:    "Retry Doc",
		URL:      "https://docs.example.com/docx/retry-test",
		Content:  "Retry content",
	}); err != nil || !material {
		t.Fatalf("UpsertArtifact(2): material=%v err=%v", material, err)
	}
	seenIDs = nil
	fail = true
	r.look(strings.ToUpper(recHex))
	r.look(recHex)
	wantV2 := "artifact-" + recHex + "-2-v1"
	if !slices.Equal(seenIDs, []string{wantV2, wantV2}) {
		t.Fatalf("retry client_msg_ids = %v, want [%s %s]", seenIDs, wantV2, wantV2)
	}
	if got := r.s.room.photoTriesOf(wantV2); got != 2 {
		t.Fatalf("photoTriesOf(%s) = %d, want 2", wantV2, got)
	}
	fail = false
	r.look(strings.ToUpper(recHex))
	if got := r.s.room.photoTriesOf(wantV2); got != 0 {
		t.Fatalf("photoTriesOf(%s) after delivery = %d, want 0", wantV2, got)
	}
}

func TestMeetingRoomStartToolNamesNegotiation(t *testing.T) {
	work := []recordingwire.RoomWorkTool{
		{Name: "kb_search", Legacy: true},
		{Name: "kb_list"},
		{Name: "kb_get"},
		{Name: "phone_calendar_events", Legacy: true},
		{Name: "phone_calendar_create_event", Write: true},
	}
	legacy := meetingRoomStartToolNames(0, work)
	if len(legacy) != meetingRoomLegacyMaxTools {
		t.Fatalf("legacy tools count = %d (%v), want %d", len(legacy), legacy, meetingRoomLegacyMaxTools)
	}
	full := meetingRoomStartToolNames(24, work)
	if len(full) != len(meetingRoomToolNames())+len(work) {
		t.Fatalf("full tools count = %d (%v), want %d", len(full), full, len(meetingRoomToolNames())+len(work))
	}
	// When maxTools is between 8 and len(full), write tools are dropped first before any read-only tool.
	capped := meetingRoomStartToolNames(len(full)-1, work)
	if len(capped) != len(full)-1 || slices.Contains(capped, "phone_calendar_create_event") {
		t.Fatalf("capped tools = %v, want phone_calendar_create_event dropped first", capped)
	}
}

func TestMeetingRoomWebReadTogglePassedToNode(t *testing.T) {
	// Fake node advertises web_read:true so both default (off) and opt-in (on) paths exercise the hub setting.
	enableNodeWebRead := func(r *roomFixture) {
		r.f.mu.Lock()
		orig := r.f.nodes[DeviceAssistantGuestPrepare]
		r.f.nodes[DeviceAssistantGuestPrepare] = func(dev string, params json.RawMessage) (any, error) {
			out, err := orig(dev, params)
			if err != nil {
				return out, err
			}
			m := out.(map[string]any)
			m["web_read"] = true
			return m, nil
		}
		r.f.mu.Unlock()
	}

	// 1. Older node (does not advertise web_read) with MeetingRoomWebRead=true: hub sends guest.web_read=false
	// and CLAUDE.md promises neither web search nor web fetch.
	rOld := newRoomFixture(t)
	rOld.s.set.MeetingRoomWebRead = true
	rOld.roomUp(meetingRec, recordingwire.AttendanceParticipant)
	sendsOld := rOld.sends()
	if len(sendsOld) != 1 {
		t.Fatalf("older node sends = %d, want 1", len(sendsOld))
	}
	guestOld, _ := sendsOld[0]["guest"].(map[string]any)
	if guestOld["web_read"] != false {
		t.Fatalf("guest.web_read (older node, setting on) = %v, want false", guestOld["web_read"])
	}
	mdOld, _ := rOld.prepared[len(rOld.prepared)-1]["claude_md"].(string)
	if strings.Contains(mdOld, "web search") || strings.Contains(mdOld, "web fetch") {
		t.Fatalf("older node CLAUDE.md should not promise web tools:\n%s", mdOld)
	}

	// 2. Default (MeetingRoomWebRead unset/false) on capable node: hub sends guest.web_read=false
	// and CLAUDE.md promises web search only (not web fetch).
	rOff := newRoomFixture(t)
	enableNodeWebRead(rOff)
	rOff.roomUp(meetingRec, recordingwire.AttendanceParticipant)
	sendsOff := rOff.sends()
	if len(sendsOff) != 1 {
		t.Fatalf("default sends = %d, want 1", len(sendsOff))
	}
	guestOff, _ := sendsOff[0]["guest"].(map[string]any)
	if guestOff["web_read"] != false {
		t.Fatalf("guest.web_read (default off) = %v, want false", guestOff["web_read"])
	}
	mdOff, _ := rOff.prepared[len(rOff.prepared)-1]["claude_md"].(string)
	if !strings.Contains(mdOff, "web search looks up") || strings.Contains(mdOff, "web fetch") {
		t.Fatalf("default off CLAUDE.md should mention web search only:\n%s", mdOff)
	}

	// 3. Opt-in (MeetingRoomWebRead=true) on capable node: hub sends guest.web_read=true
	// and CLAUDE.md promises web search and web fetch.
	rOn := newRoomFixture(t)
	enableNodeWebRead(rOn)
	rOn.s.set.MeetingRoomWebRead = true
	rOn.roomUp(meetingRec, recordingwire.AttendanceParticipant)
	sendsOn := rOn.sends()
	if len(sendsOn) != 1 {
		t.Fatalf("opt-in sends = %d, want 1", len(sendsOn))
	}
	guestOn, _ := sendsOn[0]["guest"].(map[string]any)
	if guestOn["web_read"] != true {
		t.Fatalf("guest.web_read (opt-in on) = %v, want true", guestOn["web_read"])
	}
	mdOn, _ := rOn.prepared[len(rOn.prepared)-1]["claude_md"].(string)
	if !strings.Contains(mdOn, "web search and web fetch") {
		t.Fatalf("opt-in on CLAUDE.md should mention web search and web fetch:\n%s", mdOn)
	}
}
