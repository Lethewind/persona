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
