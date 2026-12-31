//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"slices"
	"strings"
	"testing"
	"time"
)

func logicalUndeliveredFor(t *testing.T, s *Service, machine, session string) []proto.UndeliveredMessage {
	t.Helper()
	views, ok := s.logicalHistory().LogicalUndeliveredViews(t.Context())
	if !ok {
		t.Fatal("undelivered logical input could not be read")
	}
	return views[[2]string{machine, session}]
}

func undeliveredByID(list []proto.UndeliveredMessage, id string) (proto.UndeliveredMessage, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return proto.UndeliveredMessage{}, false
}

func TestLogicalQueueSettlesOnlyConfirmedStartupRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sendErr error
		refused bool
	}{
		{"startup failed", &rpc.Error{Code: "assistant_start_failed", Message: "process could not start", Data: json.RawMessage(`{"delivered": "none"}`)}, true},
		{"writer busy", &rpc.Error{Code: "codex_writer_busy", Message: "thread already has an active writer", Data: json.RawMessage(`{"delivered":"none"}`)}, true},
		{"legacy writer", &rpc.Error{Message: "codex: thread example already has an active writer (-32600)"}, true},
		{"writer without data", &rpc.Error{Code: "codex_writer_busy"}, true},
		{"unrelated invalid request", &rpc.Error{Message: "codex: invalid input (-32600)"}, false},
		{"transport timeout", context.DeadlineExceeded, false},
		{"unknown delivery with nested detail", &rpc.Error{Code: "codex_writer_busy", Data: json.RawMessage(`{"delivered":"unknown","detail":{"delivered":"none"}}`)}, false},
		{"delivery unknown code", &rpc.Error{Code: "delivery_unknown", Data: json.RawMessage(`{"delivered":"none"}`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, d, _ := historyFixture(t, func(string, ...any) {})
			ctx := t.Context()
			const machine, session = "server", "side-chat"
			f.setSessions(machine, proto.Session{SessionID: session, Assistant: true, Agent: "codex", Rev: 100})
			if err := d.AdoptConversation(ctx, machine, session, "active", "codex", "history"); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"first", "later"} {
				payload, err := json.Marshal(logicalInput{Method: DeviceAssistantSend, Params: map[string]any{"text": id + " words", "client_msg_id": id}})
				if err != nil {
					t.Fatal(err)
				}
				if err := d.EnqueueConversationInput(ctx, machine, session, id, 1, payload); err != nil {
					t.Fatal(err)
				}
			}
			sends := map[string]int{}
			f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
				var p struct {
					ID string `json:"client_msg_id"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				sends[p.ID]++
				if p.ID == "first" {
					return nil, tc.sendErr
				}
				return map[string]string{"session_id": session}, nil
			})
			receipts := 0
			f.answerNode("assistant.segment.input", func(string, json.RawMessage) (any, error) {
				receipts++
				return map[string]bool{"accepted": false}, nil
			})
			for range 2 {
				c, err := d.LogicalConversation(ctx, machine, session)
				if err != nil || c == nil {
					t.Fatalf("load logical conversation: %v", err)
				}
				if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil && !errors.Is(err, tc.sendErr) {
					t.Fatal(err)
				}
			}
			first, ok := undeliveredByID(logicalUndeliveredFor(t, s, machine, session), "first")
			if tc.refused {
				if sends["first"] != 1 || sends["later"] != 1 || receipts != 0 {
					t.Fatalf("confirmed refusal did not release the queue: sends=%v receipt checks=%d", sends, receipts)
				}
				if !ok || first.State != proto.UndeliveredFailed || first.Text != "first words" || !first.Deadline.IsZero() {
					t.Fatalf("confirmed refusal did not keep a failed message for retry: %+v", first)
				}
			} else {
				if sends["first"] != 1 || sends["later"] != 0 || receipts != 1 {
					t.Fatalf("uncertain attempt was retried or overtaken: sends=%v receipt checks=%d", sends, receipts)
				}
				if !ok || first.Reason != proto.UndeliveredAwaitingReceipt || first.Deadline.Sub(first.Since) != logicalhistory.LogicalInputDeliveryDeadline {
					t.Fatalf("uncertain attempt lost its delivery deadline: %+v", first)
				}
			}
		})
	}
}

func TestLogicalOwnerImageAfterCodexSwitch(t *testing.T) {
	busy := &rpc.Error{Code: "codex_writer_busy", Message: "thread already has an active writer", Data: json.RawMessage(`{"delivered":"none"}`)}
	for _, tc := range []struct {
		name         string
		idleAccepted bool
		firstErr     error
		nextSession  string
	}{
		{"refusal after idle switch", true, busy, "target-chat"},
		{"refusal during first turn", false, busy, "side-chat"},
		{"lost reply", true, context.DeadlineExceeded, "target-chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, d, _ := logicalPair(t, "codex")
			ctx := t.Context()
			now := time.Now()
			s.logicalInputClock = func() time.Time { return now }
			const machine, session = "server", "side-chat"
			const first, later, words = "first-owner", "later-owner", "Check this image"
			setSettings(t, s, func(cfg *Settings) { cfg.Leaders = []string{session} })
			activatePair(t, d)
			if tc.idleAccepted {
				accepted, err := d.AcceptIdleConversationSwitch(ctx, machine, session, "operation", 1)
				if err != nil || !accepted {
					t.Fatalf("accept idle switch: %t %v", accepted, err)
				}
			}
			images := []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB9sAAAAASUVORK5CYII="}}
			ingress := logicalTestDevices(newFleetDevs(), s)
			send := func(id, text string, images []proto.Image) logicalQueuedReply {
				t.Helper()
				params, err := json.Marshal(map[string]any{"session_id": session, "client_msg_id": id, "text": text, "images": images})
				if err != nil {
					t.Fatal(err)
				}
				request, err := json.Marshal(devicewire.NodeCall{
					MachineID: machine, Method: DeviceSessionSend, Params: params,
					Caller:     &devicewire.Caller{Kind: devicewire.CallerKindDevice, CredentialID: "fixture-device"},
					Submission: &devicewire.Submission{ID: devicewire.SubmissionID(id), Kind: devicewire.SubmissionKindOwner, OriginalText: text},
				})
				if err != nil {
					t.Fatal(err)
				}
				out, handled, err := ingress.Request(ctx, devicewire.MethodCall, request)
				raw, ok := out.(json.RawMessage)
				var result logicalQueuedReply
				if err != nil || !handled || !ok || json.Unmarshal(raw, &result) != nil || result.Undelivered == nil {
					t.Fatalf("owner send did not return an undelivered message: %t %s %v", handled, raw, err)
				}
				return result
			}
			if queued := send(first, words, images); !queued.Queued || queued.Undelivered.Images != 1 {
				t.Fatalf("first owner message did not queue its image: %+v", queued.Undelivered)
			}
			send(later, "Continue", nil)
			sends, receipts := map[string]int{}, 0
			f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
				var p struct {
					SessionID string        `json:"session_id"`
					ClientID  string        `json:"client_msg_id"`
					Text      string        `json:"text"`
					Images    []proto.Image `json:"images"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				sends[p.ClientID]++
				if p.ClientID == first {
					if !strings.Contains(p.Text, words) || !slices.Equal(p.Images, images) {
						t.Fatal("dispatch did not preserve the owner's text and image")
					}
					if sends[first] == 1 {
						if p.SessionID != "target-chat" {
							t.Fatalf("first turn went to %q", p.SessionID)
						}
						return nil, tc.firstErr
					}
				}
				if p.SessionID != tc.nextSession {
					t.Fatalf("follow-up dispatch went to %q, want %q", p.SessionID, tc.nextSession)
				}
				return map[string]bool{"ok": true}, nil
			})
			f.answerNode("assistant.segment.input", func(_ string, raw json.RawMessage) (any, error) {
				receipts++
				if !strings.Contains(string(raw), `"session_id":"target-chat"`) || !strings.Contains(string(raw), `"client_msg_id":"first-owner"`) {
					t.Fatal("receipt check did not use the original dispatch identity")
				}
				return map[string]bool{"accepted": false}, nil
			})
			drain := func() {
				t.Helper()
				c, err := d.LogicalConversation(ctx, machine, session)
				if err != nil || c == nil {
					t.Fatalf("load the logical conversation: %v", err)
				}
				if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil && !errors.Is(err, tc.firstErr) {
					t.Fatal(err)
				}
			}
			drain()
			drain()
			head, ok := undeliveredByID(logicalUndeliveredFor(t, s, machine, session), first)
			if tc.firstErr != busy {
				if !ok || head.Reason != proto.UndeliveredAwaitingReceipt || head.Deadline.Sub(head.Since) != logicalhistory.LogicalInputDeliveryDeadline ||
					sends[first] != 1 || sends[later] != 0 || receipts != 1 {
					t.Fatalf("uncertain owner input lost its receipt wait: %+v sends=%v receipts=%d", head, sends, receipts)
				}
				now = head.Deadline.Add(time.Second)
				drain()
				head, ok = undeliveredByID(logicalUndeliveredFor(t, s, machine, session), first)
				if !ok || head.State != proto.UndeliveredFailed || head.Images != 1 || sends[first] != 1 || sends[later] != 1 {
					t.Fatalf("expiry did not release later input and retain the unconfirmed message: %+v sends=%v", head, sends)
				}
				return
			}
			if !ok || head.State != proto.UndeliveredFailed || head.Text != words || head.Images != 1 || !head.Deadline.IsZero() ||
				head.Error != i18n.T(s.lang(ctx), "assistant-undelivered.not_started") || sends[first] != 1 || sends[later] != 1 || receipts != 0 {
				t.Fatalf("confirmed refusal did not leave one visible failure and release the next input: %+v sends=%v receipts=%d", head, sends, receipts)
			}
			if duplicate := send(first, words, images); !duplicate.Duplicate || duplicate.Undelivered.State != proto.UndeliveredFailed {
				t.Fatalf("repeating the owner request replaced its failure: %+v", duplicate)
			}
			path := "/api/v1/assistant/conversations/" + session + "/undelivered/" + first + "/retry"
			for _, repeated := range []bool{false, true} {
				status, raw := conversationSwitchTestCall(t, s, "POST", path, "", "{}")
				var reply logicalOwnerActionReply
				if status != 200 || json.Unmarshal(raw, &reply) != nil || !reply.OK || reply.Repeated != repeated {
					t.Fatalf("owner retry: %d %s", status, raw)
				}
			}
			drain()
			drain()
			if sends[first] != 2 || sends[later] != 1 || receipts != 0 || len(logicalUndeliveredFor(t, s, machine, session)) != 0 {
				t.Fatalf("owner retry did not send the original input exactly once: sends=%v receipts=%d", sends, receipts)
			}
		})
	}
}

// The reported bug: a message sent behind an unconfirmed one was answered "ok" and then nothing showed. Now the
// send answers with its bubble and why, the row shows both inputs, and past the deadline the unconfirmed one expires
// (never sent again) while the queue behind it goes on by itself. Retry sends it exactly once more; Delete drops it.
func TestLogicalUnconfirmedInputExpiresReleasesQueueAndRetriesOnce(t *testing.T) {
	s, f, d, _ := logicalPair(t, "pi")
	ctx := t.Context()
	activatePair(t, d)
	sends := map[string]int{}
	texts := map[string]string{}
	lose := true
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		id, _ := p["client_msg_id"].(string)
		sends[id]++
		texts[id], _ = p["text"].(string)
		if lose && id == "lost" {
			return nil, errors.New("fake connection lost after acceptance")
		}
		return map[string]any{"session_id": "target-chat"}, nil
	})
	receipts := 0
	f.answerNode("assistant.segment.input", func(_ string, _ json.RawMessage) (any, error) {
		receipts++
		return map[string]bool{"accepted": false}, nil // absent: uncertain
	})
	now := time.Now()
	s.logicalInputClock = func() time.Time { return now }

	raw, _ := json.Marshal(map[string]any{"session_id": "side-chat", "client_msg_id": "lost", "text": "first words"})
	if _, _, err := s.logicalCall(ctx, "server", DeviceAssistantSend, raw); err != nil {
		t.Fatal(err)
	}
	c, _ := d.LogicalConversation(ctx, "server", "side-chat")
	_ = s.logicalHistory().DrainLogicalInput(ctx, d, c) // dispatched; the reply is lost: in doubt

	// Sent now, behind the unconfirmed one: the answer says so at once, with the bubble.
	raw, _ = json.Marshal(map[string]any{"session_id": "side-chat", "client_msg_id": "later", "text": "second words"})
	out, _, err := s.logicalCall(ctx, "server", DeviceAssistantSend, raw)
	if err != nil {
		t.Fatal(err)
	}
	var reply logicalQueuedReply
	if err := json.Unmarshal(out, &reply); err != nil || !reply.Queued || reply.Delivered != logicalDeliveredLater || reply.Undelivered == nil {
		t.Fatalf("queued send answered as a plain success: %s %v", out, err)
	}
	if u := reply.Undelivered; u.ID != "later" || u.State != proto.UndeliveredWaiting || u.Reason != proto.UndeliveredBehindUnconfirmed || u.BlockedBy != wireids.ClientMsgID("lost") || u.Ahead != 1 || u.Text != "second words" || u.Error == "" {
		t.Fatalf("queued bubble does not say where it waits: %+v", u)
	}
	list := logicalUndeliveredFor(t, s, "server", "side-chat")
	head, ok := undeliveredByID(list, "lost")
	if !ok || head.Reason != proto.UndeliveredAwaitingReceipt || head.State != proto.UndeliveredWaiting || head.Behind != 1 || head.Deadline.Sub(head.Since) != logicalhistory.LogicalInputDeliveryDeadline {
		t.Fatalf("unconfirmed head not shown with its deadline: %+v", list)
	}
	row := proto.Session{State: proto.StateIdle, Undelivered: &list}
	if got := logicalDeliveryState(row); got != proto.StateWorking {
		t.Fatalf("row with undelivered input shown as %s", got)
	}

	// Within the deadline: asked again, still waiting, nothing sent again, nothing overtakes.
	for range 2 {
		c, _ = d.LogicalConversation(ctx, "server", "side-chat")
		_ = s.logicalHistory().DrainLogicalInput(ctx, d, c)
	}
	if sends["lost"] != 1 || sends["later"] != 0 || receipts == 0 {
		t.Fatalf("ambiguous input repeated or overtaken before its deadline: %v receipts=%d", sends, receipts)
	}

	// Past it: expired, the queue goes on by itself in the same pass.
	now = now.Add(logicalhistory.LogicalInputDeliveryDeadline + time.Second)
	c, _ = d.LogicalConversation(ctx, "server", "side-chat")
	if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil {
		t.Fatal(err)
	}
	if sends["lost"] != 1 || sends["later"] != 1 {
		t.Fatalf("expiry did not release the queue exactly once: %v", sends)
	}
	list = logicalUndeliveredFor(t, s, "server", "side-chat")
	expired, ok := undeliveredByID(list, "lost")
	if !ok || len(list) != 1 || expired.State != proto.UndeliveredFailed || expired.Reason != proto.UndeliveredReceiptExpired || expired.Text != "first words" {
		t.Fatalf("expired input not kept for its owner: %+v", list)
	}
	row = proto.Session{State: proto.StateIdle, Undelivered: &list}
	if got := logicalDeliveryState(row); got != proto.StateIdle {
		t.Fatalf("expired input changed idle state to %s", got)
	}
	c, _ = d.LogicalConversation(ctx, "server", "side-chat")
	if c.Switch != nil {
		t.Fatalf("switch did not settle after its first input expired: %+v", c.Switch)
	}
	// The switch context the lost first turn carried goes with the next input instead.
	if !strings.Contains(texts["later"], "fake source summary") || !strings.Contains(texts["later"], "second words") {
		t.Fatalf("expired first input dropped the switch context: %q", texts["later"])
	}
	for range 2 {
		c, _ = d.LogicalConversation(ctx, "server", "side-chat")
		if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil {
			t.Fatal(err)
		}
	}
	if sends["lost"] != 1 {
		t.Fatalf("expired input sent again by itself: %v", sends)
	}

	// Retry: a reader cannot; the owner's second tap does nothing more.
	lose = false
	path := "/api/v1/assistant/conversations/side-chat/undelivered/lost/retry"
	if code, _ := conversationSwitchTestCall(t, s, "POST", path, "reader", "{}"); code != 403 {
		t.Fatalf("reader retried: %d", code)
	}
	code, body := conversationSwitchTestCall(t, s, "POST", path, "", "{}")
	if code != 200 || strings.Contains(string(body), "repeated") {
		t.Fatalf("retry: %d %s", code, body)
	}
	code, body = conversationSwitchTestCall(t, s, "POST", path, "", "{}")
	if code != 200 || !strings.Contains(string(body), `"repeated":true`) {
		t.Fatalf("second tap: %d %s", code, body)
	}
	for range 2 {
		c, _ = d.LogicalConversation(ctx, "server", "side-chat")
		if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil {
			t.Fatal(err)
		}
	}
	if sends["lost"] != 2 {
		t.Fatalf("retry did not send exactly once more: %v", sends)
	}
	if list := logicalUndeliveredFor(t, s, "server", "side-chat"); len(list) != 0 {
		t.Fatalf("delivered input still shown: %+v", list)
	}
	// Delete on a delivered input changes nothing.
	if code, _ := conversationSwitchTestCall(t, s, "DELETE", "/api/v1/assistant/conversations/side-chat/undelivered/lost", "", ""); code != 409 {
		t.Fatalf("delete of a delivered input: %d", code)
	}
}

func TestLogicalExpiredInputDeleteIsAuditedAndIdempotent(t *testing.T) {
	s, f, d, _ := logicalPair(t, "pi")
	ctx := t.Context()
	activatePair(t, d)
	sends := 0
	f.answerNode(DeviceAssistantSend, func(string, json.RawMessage) (any, error) {
		sends++
		return nil, errors.New("fake connection lost after acceptance")
	})
	f.answerNode("assistant.segment.input", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("fake target unreachable") // receipt cannot be read at all
	})
	now := time.Now()
	s.logicalInputClock = func() time.Time { return now }
	raw, _ := json.Marshal(map[string]any{"session_id": "side-chat", "client_msg_id": "gone", "text": "drop me"})
	if _, _, err := s.logicalCall(ctx, "server", DeviceAssistantSend, raw); err != nil {
		t.Fatal(err)
	}
	c, _ := d.LogicalConversation(ctx, "server", "side-chat")
	_ = s.logicalHistory().DrainLogicalInput(ctx, d, c)
	path := "/api/v1/assistant/conversations/side-chat/undelivered/gone"
	if code, _ := conversationSwitchTestCall(t, s, "DELETE", path, "", ""); code != 409 {
		t.Fatalf("input still awaiting its receipt was deleted: %d", code)
	}
	now = now.Add(logicalhistory.LogicalInputDeliveryDeadline + time.Second)
	c, _ = d.LogicalConversation(ctx, "server", "side-chat")
	if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code, body := conversationSwitchTestCall(t, s, "DELETE", path, "", ""); code != 200 {
			t.Fatalf("delete: %d %s", code, body)
		}
	}
	if code, _ := conversationSwitchTestCall(t, s, "POST", path+"/retry", "", "{}"); code != 409 {
		t.Fatalf("retry after delete: %d", code)
	}
	if list := logicalUndeliveredFor(t, s, "server", "side-chat"); len(list) != 0 || sends != 1 {
		t.Fatalf("deleted input still shown or sent again: %+v sends=%d", list, sends)
	}
}
