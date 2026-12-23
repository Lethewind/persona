package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	orig := &Frame{
		SeqID:   42,
		LogID:   999,
		Service: 7,
		Method:  FrameData,
		Headers: []Header{
			{Key: "type", Value: "event"},
			{Key: "message_id", Value: "om_123"},
			{Key: "sum", Value: "2"},
			{Key: "seq", Value: "0"},
		},
		PayloadEncoding: "utf-8",
		PayloadType:     "application/json",
		Payload:         []byte(`{"hello":"world"}`),
		LogIDNew:        "log_abc",
	}
	raw := orig.Marshal()
	got, err := UnmarshalFrame(raw)
	if err != nil {
		t.Fatalf("UnmarshalFrame failed: %v", err)
	}
	if got.SeqID != orig.SeqID || got.LogID != orig.LogID || got.Service != orig.Service || got.Method != orig.Method {
		t.Fatalf("header mismatch: got %+v want %+v", got, orig)
	}
	if got.Header("type") != "event" || got.Header("message_id") != "om_123" {
		t.Fatalf("headers lost: %+v", got.Headers)
	}
	if sum, ok := got.HeaderInt("sum"); !ok || sum != 2 {
		t.Fatalf("HeaderInt(sum) = %d, %v", sum, ok)
	}
	if string(got.Payload) != string(orig.Payload) || got.LogIDNew != orig.LogIDNew {
		t.Fatalf("payload mismatch: got %q / %q", got.Payload, got.LogIDNew)
	}
}

func TestExtractMeetingNo(t *testing.T) {
	cases := map[string]string{
		"https://vc.feishu.cn/j/123456789": "123456789",
		"123-456-789":                      "123456789",
		"meeting 987654321":                "987654321",
		"too-short-123":                    "",
	}
	for in, want := range cases {
		if got := ExtractMeetingNo(in); got != want {
			t.Errorf("ExtractMeetingNo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientTokenAndMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_test", "expire": 7200})
		case "/open-apis/bot/v3/info":
			if r.Header.Get("Authorization") != "Bearer tok_test" {
				t.Errorf("bad auth header: %s", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]string{"open_id": "ou_bot", "app_name": "TestBot"}})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_999"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	info, err := c.BotInfo(context.Background())
	if err != nil || info.OpenID != "ou_bot" {
		t.Fatalf("BotInfo = %+v, %v", info, err)
	}
	mid, err := c.BotJoinMeeting(context.Background(), "", "123456789", "")
	if err != nil || mid != "mt_999" {
		t.Fatalf("BotJoinMeeting = %q, %v", mid, err)
	}
}

func TestParseMeetingActivityEvent(t *testing.T) {
	t.Run("flat caption payload", func(t *testing.T) {
		raw := []byte(`{
			"event_id": "ev_cap_1",
			"meeting_id": "mt_100",
			"activity_event_type": "caption",
			"speaker_name": "Alice",
			"speaker_open_id": "ou_alice",
			"text": "Hey helper, summarize the latency issue",
			"timestamp": 1730000000000
		}`)
		got, err := ParseMeetingActivityEvent("hdr_ev_fallback", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if got.EventID != "ev_cap_1" || got.MeetingID != "mt_100" || got.SpeakerName != "Alice" || got.SpeakerOpenID != "ou_alice" {
			t.Fatalf("unexpected parsed fields: %+v", got)
		}
		if got.IsChat || got.IsBot || got.IsEnded {
			t.Fatalf("expected human live caption, got %+v", got)
		}
		if got.Timestamp.Unix() != 1730000000 {
			t.Fatalf("unexpected timestamp: %v", got.Timestamp)
		}
	})

	t.Run("nested chat message with JSON text and mentions", func(t *testing.T) {
		raw := []byte(`{
			"meeting": {"id": "mt_200"},
			"payload": {
				"activity_event_type": "chat_message",
				"sender": {"name": "Bob", "id": {"open_id": "ou_bob"}, "sender_type": "user"},
				"message": {
					"message_id": "om_chat_1",
					"message_type": "text",
					"content": "{\"text\":\"@_user_1 what was decided?\"}",
					"mentions": [{"key": "@_user_1", "name": "OpsBot", "id": {"open_id": "ou_bot"}}]
				},
				"create_time": "1730000010"
			}
		}`)
		got, err := ParseMeetingActivityEvent("hdr_2", raw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if got.MeetingID != "mt_200" || got.EventID != "om_chat_1" || !got.IsChat || got.IsBot {
			t.Fatalf("unexpected chat activity: %+v", got)
		}
		if got.Text != "@_user_1 what was decided?" {
			t.Fatalf("unexpected unwrapped text: %q", got.Text)
		}
		if len(got.Mentions) != 1 || got.Mentions[0].OpenID != "ou_bot" {
			t.Fatalf("unexpected mentions: %+v", got.Mentions)
		}
	})

	t.Run("bot self message and meeting ended", func(t *testing.T) {
		botRaw := []byte(`{
			"meeting_id": "mt_300",
			"activity_event_type": "chat_message",
			"sender_type": "app",
			"text": "I joined the meeting."
		}`)
		got, err := ParseMeetingActivityEvent("hdr_bot", botRaw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent failed: %v", err)
		}
		if !got.IsBot || got.EventID != "hdr_bot" {
			t.Fatalf("expected bot event with header event_id fallback, got %+v", got)
		}

		endRaw := []byte(`{"meeting_id": "mt_300", "activity_event_type": "meeting_ended"}`)
		endEv, err := ParseMeetingActivityEvent("hdr_end", endRaw)
		if err != nil {
			t.Fatalf("ParseMeetingActivityEvent ended failed: %v", err)
		}
		if !endEv.IsEnded {
			t.Fatalf("expected IsEnded=true, got %+v", endEv)
		}
	})

	t.Run("polled MeetingEvent normalization", func(t *testing.T) {
		var polled MeetingEvent
		polled.EventID = "ev_poll_1"
		polled.EventType = "vc.bot.meeting_activity_v1"
		polled.Timestamp = "1730000020"
		polled.Payload.ActivityEventType = "chat_message"
		polled.Payload.SenderName = "Carol"
		polled.Payload.SenderOpenID = "ou_carol"
		polled.Payload.Content = `{"text":"@OpsBot status?"}`

		act := MeetingEventToActivity("mt_400", polled)
		if act.Source != "poll" || !act.IsChat || act.SpeakerName != "Carol" || act.Text != "@OpsBot status?" {
			t.Fatalf("unexpected normalized poll event: %+v", act)
		}
	})
}
