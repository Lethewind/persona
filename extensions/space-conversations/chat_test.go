package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// chatHub answers the space conversation routes: mode "ok" (a hub with them), "old" (a hub without: 403 with no scope),
// "gone" (the conversation is no longer an open one of the space), "offline".
type chatHub struct {
	mu    sync.Mutex
	mode  string
	sends []map[string]string
	paths []string
}

func (h *chatHub) start(t *testing.T) *App {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.paths = append(h.paths, r.Method+" "+r.URL.RequestURI())
		switch h.mode {
		case "old":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"not allowed for extension tokens"}`))
			return
		case "gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no such open conversation in this space"}`))
			return
		case "offline":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"offline"}`))
			return
		}
		if r.URL.Path != "/api/v1/assistant/tracks/reading/conversations/s-1/messages" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			h.sends = append(h.sends, in)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"conversation":{"session_id":"s-1","machine_id":"m-1","title":"Weekly reading","space":"reading"},
			"messages":[{"seq":1,"at":"2026-11-01T08:00:00Z","role":"user","text":"What next?"},
			{"seq":2,"at":"2026-11-01T08:01:00Z","role":"assistant","text":"Try **chapter 3**.","truncated":true}]}`))
	}))
	t.Cleanup(srv.Close)
	return &App{client: NewClient(srv.URL, "test-token")}
}

var chatValues = map[string]string{"slug": "reading", "sid": "s-1", "mid": "m-1"}

func viewText(v *wire.View) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// On iOS a conversation row pushes the conversation page with the conversation in its state; other platforms keep
// the persona://tracks link.
func TestChatRowPushesThePageOnIOS(t *testing.T) {
	a := (&chatHub{mode: "ok"}).start(t)
	for _, id := range []string{"chat", "chat:s-1"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", Action: id, Values: chatValues, Platform: wire.PlatformIos, UIVersion: 8}})
		if err != nil || res.Push == nil || res.Push.UI != chatUI || res.OpenURL != "" || res.View != nil {
			t.Fatalf("%s on iOS: %#v %v", id, res, err)
		}
		st, ok := decodeChatState(res.Push.State)
		if !ok || st.Slug != "reading" || st.Session != "s-1" || st.Machine != "m-1" {
			t.Fatalf("%s state %q", id, res.Push.State)
		}
	}
	for _, platform := range []string{wire.PlatformWeb, ""} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", Action: "chat:s-1", Values: chatValues, Platform: platform}})
		if err != nil || res.OpenURL != "persona://tracks/m-1/reading/s-1" || res.Push != nil {
			t.Fatalf("%q: %#v %v", platform, res, err)
		}
	}
	// An invalid row still answers a notice, never a push.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", Action: "chat", Values: map[string]string{"slug": "reading", "sid": "s/1", "mid": "m-1"}, Platform: wire.PlatformIos}})
	if err != nil || res.Push != nil || res.Toast == "" {
		t.Fatalf("invalid row: %#v %v", res, err)
	}
}

// The page shows the latest words, a field, Send and Refresh, and passes the view check.
func TestChatPageShowsTheConversation(t *testing.T) {
	h := &chatHub{mode: "ok"}
	a := h.start(t)
	state := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1"})
	v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Platform: wire.PlatformIos, UIVersion: 8}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	s := viewText(v)
	for _, want := range []string{`"title":"Weekly reading"`, "What next?", "chapter 3", `"name":"text"`, `"kind":"multiline"`, `"id":"send"`, `"submit":true`, `"id":"refresh"`, "侧边栏"} {
		if !strings.Contains(s, want) {
			t.Errorf("view lacks %s: %s", want, s)
		}
	}
	if v.State != state || len(h.paths) != 1 || h.paths[0] != "GET /api/v1/assistant/tracks/reading/conversations/s-1/messages?limit=20" {
		t.Fatalf("state %q paths %v", v.State, h.paths)
	}
}

// Send hands the field's text to the conversation with an id and draws the page again; empty text sends nothing.
func TestChatPageSends(t *testing.T) {
	h := &chatHub{mode: "ok"}
	a := h.start(t)
	state := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1"})
	res, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Action: chatSendID, Values: map[string]string{"text": "  Thanks  "}, Platform: wire.PlatformIos}})
	if err != nil || res.View == nil || res.Toast != "已发送" {
		t.Fatalf("send: %#v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if len(h.sends) != 1 || h.sends[0]["text"] != "Thanks" || !strings.HasPrefix(h.sends[0]["client_msg_id"], "space-conv-") {
		t.Fatalf("sends %v", h.sends)
	}
	res, err = a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Action: chatSendID, Values: map[string]string{"text": "   "}}})
	if err != nil || res.Toast == "" || res.View != nil || len(h.sends) != 1 {
		t.Fatalf("empty send: %#v %v sends %d", res, err, len(h.sends))
	}
	res, err = a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Action: chatRefreshID}})
	if err != nil || res.View == nil {
		t.Fatalf("refresh: %#v %v", res, err)
	}
}

// A hub without the routes, a conversation gone from the space, an offline computer and a bad state all draw a page
// that says so (never an error page, never a link).
func TestChatPageDegrades(t *testing.T) {
	state := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1"})
	for mode, want := range map[string]string{"old": "这版 Hub 还不能", "gone": "已不在这个空间", "offline": "暂时离线"} {
		h := &chatHub{mode: mode}
		a := h.start(t)
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Platform: wire.PlatformIos}})
		if err != nil || wire.CheckView(v) != nil || !strings.Contains(viewText(v), want) {
			t.Fatalf("%s: %v %s", mode, err, viewText(v))
		}
		res, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Action: chatSendID, Values: map[string]string{"text": "hi"}}})
		if err != nil || res.Toast == "" || res.OpenURL != "" {
			t.Fatalf("%s send: %#v %v", mode, res, err)
		}
	}
	a := (&chatHub{mode: "ok"}).start(t)
	for _, bad := range []string{"", "{", `{"s":"health","i":"s-1"}`, `{"s":"reading","i":"a/b"}`} {
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: bad}})
		if err != nil || wire.CheckView(v) != nil || !strings.Contains(viewText(v), "信息不完整") {
			t.Fatalf("state %q: %v %s", bad, err, viewText(v))
		}
	}
}
