package aside

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	openPattern    = "POST /api/v1/assistant/conversations/{id}/aside"
	promotePattern = "POST /api/v1/assistant/conversations/{id}/aside/promote"
)

// fakeHost is the side chats' Host on a platformtest.FakeBase: the origin book is a map of origins and refs, and the
// rest answers as the test sets it.
type fakeHost struct {
	*platformtest.FakeBase

	mu         sync.Mutex
	origins    map[string]string // conversation id -> origin
	refs       map[string]string // conversation id -> origin_ref
	unreadable bool              // the origins cannot be read
	announced  bool
	guests     map[string]bool
	visitors   map[string]bool // in a private-chat visitor's tree, or whose cannot be told
	machine    string          // DirectionMachine's answer
	started    []assistantwire.StartParams
	promoted   []string
	promoteErr error
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), origins: map[string]string{}, refs: map[string]string{},
		guests: map[string]bool{}, visitors: map[string]bool{"visitor": true, "unsure": true}, machine: "box", announced: true}
	h.SetSessions("box",
		proto.Session{SessionID: "main1", Assistant: true, Title: " Main chat ", Space: "health"},
		proto.Session{SessionID: "plain", Title: "an Agent"},
		proto.Session{SessionID: "old", Assistant: true, Archived: true},
		proto.Session{SessionID: "background", Assistant: true},
		proto.Session{SessionID: "room", Assistant: true},
		proto.Session{SessionID: "guest", Assistant: true},
		proto.Session{SessionID: "visitor", Assistant: true},
		proto.Session{SessionID: "unsure", Assistant: true},
		proto.Session{SessionID: "inbox1", Assistant: true},
		proto.Session{SessionID: "task1", Assistant: true},
		proto.Session{SessionID: "side1", Assistant: true})
	h.guests["guest"] = true
	h.origins["inbox1"] = conversationhistory.OriginInbox
	h.origins["task1"] = conversationhistory.OriginTask
	h.origins["side1"], h.refs["side1"] = conversationhistory.OriginAside, "main1"
	return h
}

func (h *fakeHost) AppLang(_ context.Context, lang string) i18n.Lang {
	if lang == "" {
		return "en"
	}
	return i18n.Lang(lang)
}

func (h *fakeHost) AsideParent(_ context.Context, _, id string) (string, bool, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch o, ok := h.origins[id]; {
	case h.unreadable:
		return "", false, false, false
	case !ok:
		return "", false, true, false
	case o != conversationhistory.OriginAside:
		return "", false, true, true
	}
	return h.refs[id], true, true, true
}

func (h *fakeHost) DirectionMachine(context.Context, string) string { return h.machine }

func (h *fakeHost) GuestOrVisitor(_ context.Context, _, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guests[id] || h.visitors[id], nil
}

func (h *fakeHost) IsBackground(_ context.Context, id string) bool { return id == "background" }

func (h *fakeHost) IsRoom(session string) bool { return session == "room" }

func (h *fakeHost) OriginSet(_ context.Context, _, id, origin, ref, _ string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.origins[id], h.refs[id] = origin, ref
}

func (h *fakeHost) OriginOf(_ context.Context, id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.origins[id], !h.unreadable
}

func (h *fakeHost) PromoteAsideOrigin(_ context.Context, _, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.promoteErr != nil {
		return h.promoteErr
	}
	h.promoted = append(h.promoted, id)
	h.origins[id], h.refs[id] = conversationhistory.OriginUser, ""
	return nil
}

func (h *fakeHost) NodeAnnounced(string) bool { return h.announced }

func (h *fakeHost) Start(_ context.Context, p assistantwire.StartParams) (proto.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.started = append(h.started, p)
	return proto.Session{MachineID: p.MachineID, SessionID: "new1"}, nil
}

// call is one node call the fake answered.
type call struct {
	machine, method string
	params          map[string]any
}

// answerNode answers the node calls with fn and keeps each, in order.
func answerNode(h *fakeHost, fn func(method string, params map[string]any) (any, error)) func() []call {
	var mu sync.Mutex
	var calls []call
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		calls = append(calls, call{target, method, p})
		mu.Unlock()
		return fn(method, p)
	})
	return func() []call {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func TestAsideTitleSkipsQuotedContext(t *testing.T) {
	if got := asideTitle("> [Example chat](/s/box/chat?at=reply)\n>\n> A selected passage.\n\nWhy was this chosen?"); got != "Why was this chosen?" {
		t.Fatalf("title came from the quote: %q", got)
	}
	if got := asideTitle("  one\n two  " + strings.Repeat("x", 50)); got != "one two "+strings.Repeat("x", 32)+"…" {
		t.Fatalf("title not on one line and cut at %d runes: %q", asideTitleCap, got)
	}
}

// Both routes are served, and a device that may not do everything reaches neither the node nor the origins.
func TestRoutesRefuseAScopedDevice(t *testing.T) {
	h := newFakeHost(t)
	calls := answerNode(h, func(string, map[string]any) (any, error) { return nil, nil })
	New(h).Routes()
	if got := h.Patterns(); !slices.Equal(got, []string{promotePattern, openPattern}) {
		t.Fatalf("routes %v", got)
	}
	for _, pattern := range []string{openPattern, promotePattern} {
		r := httptest.NewRequest(http.MethodPost, strings.Replace(strings.TrimPrefix(pattern, "POST "), "{id}", "main1", 1),
			strings.NewReader(`{"text":"hi"}`))
		r.SetPathValue("id", "main1")
		r.Header.Set(assistantwire.RoleHeader, "extension")
		w := httptest.NewRecorder()
		h.Route(pattern)(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s for a scoped device: %d %s", pattern, w.Code, w.Body.String())
		}
	}
	if len(calls()) != 0 || len(h.origins) != 3 {
		t.Fatalf("a refused request reached the node (%v) or the origins (%v)", calls(), h.origins)
	}
}

// A side chat is refused before anything is noted or asked of the node: no question, one too long, a conversation that
// cannot have one (a private-chat visitor's among them, or one whose tree cannot be told), origins that cannot be read, a node that does not announce side chats; a node that refuses too.
func TestOpenRefusals(t *testing.T) {
	ctx := t.Context()
	h := newFakeHost(t)
	calls := answerNode(h, func(string, map[string]any) (any, error) {
		return nil, &rpc.Error{Code: "aside_unsupported", Message: "no side chats here"}
	})
	c := New(h)
	refused := func(id, text string, status int, code string) {
		t.Helper()
		_, err := c.openAside(ctx, "box", id, asideRequest{Text: text}, "en")
		if gotStatus, gotCode := SideChatRefusal(err); gotStatus != status || gotCode != code {
			t.Fatalf("%s %q: %d %s (%v), want %d %s", id, text, gotStatus, gotCode, err, status, code)
		}
	}
	refused("main1", " \n ", http.StatusBadRequest, "aside_text_required")
	refused("main1", strings.Repeat("é", asideTextCap+1), http.StatusBadRequest, "aside_text_too_long")
	for _, id := range []string{"", "nope", "plain", "old", "background", "room", "guest", "visitor", "unsure", "inbox1", "task1", "side1"} {
		refused(id, "hi", http.StatusConflict, "aside_unsupported")
	}
	h.unreadable = true
	if _, err := c.openAside(ctx, "box", "main1", asideRequest{Text: "hi"}, "en"); err == nil || !strings.Contains(err.Error(), "origins") {
		t.Fatalf("unreadable origins: %v", err)
	} else if status, _ := SideChatRefusal(err); status != 0 {
		t.Fatalf("unreadable origins went out as a refusal: %d", status)
	}
	h.unreadable, h.announced = false, false
	refused("main1", "hi", http.StatusConflict, "aside_unsupported")
	if got := calls(); len(got) != 0 || len(h.origins) != 3 {
		t.Fatalf("a refusal asked the node (%v) or noted an origin (%v)", got, h.origins)
	}
	c.AnnounceSideChats(func(machine string) bool { return machine == "box" })
	refused("main1", "hi", http.StatusConflict, "aside_unsupported") // the node's own refusal
	if got := calls(); len(got) != 1 || got[0].method != DeviceAssistantAside {
		t.Fatalf("node calls %v", got)
	}
}

// A copy: the origin is noted before the node is asked, and the question goes in as the copy's first message behind
// the side chat's note. The conversation's own machine is the one its direction names.
func TestOpenACopy(t *testing.T) {
	h := newFakeHost(t)
	var notedFirst bool
	calls := answerNode(h, func(method string, p map[string]any) (any, error) {
		if method != DeviceAssistantAside {
			return nil, nil
		}
		id, _ := p["new_session_id"].(string)
		parent, side, _, _ := h.AsideParent(context.Background(), "box", id)
		notedFirst = side && parent == "main1"
		return map[string]any{"session_id": id, "mid_turn": true}, nil
	})
	New(h).Routes()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside",
		strings.NewReader(`{"text":"> quoted\n\nWhat did the release Agent say?","client_msg_id":"c1"}`))
	r.SetPathValue("id", "main1")
	w := httptest.NewRecorder()
	h.Route(openPattern)(w, r)
	var res asideResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != http.StatusOK || err != nil || res.SessionID == "" || res.SendError != "" {
		t.Fatalf("open: %d %s", w.Code, w.Body.String())
	}
	got := calls()
	if len(got) != 2 || !notedFirst {
		t.Fatalf("calls %v, origin noted first %v", got, notedFirst)
	}
	ask, send := got[0], got[1]
	if ask.machine != "box" || ask.params["session_id"] != "main1" || ask.params["new_session_id"] != res.SessionID ||
		ask.params["title"] != "What did the release Agent say?" {
		t.Fatalf("asked %+v", ask)
	}
	text, _ := send.params["text"].(string)
	if send.method != assistantwire.DeviceAssistantSend || send.params["session_id"] != res.SessionID ||
		send.params["client_msg_id"] != "c1" || !strings.Contains(text, "Main chat") ||
		!strings.HasSuffix(text, "What did the release Agent say?") {
		t.Fatalf("first message %+v", send)
	}
}

// A copy whose first message is not delivered still opens: the error goes back beside the side chat.
func TestOpenACopyWhoseSendFails(t *testing.T) {
	h := newFakeHost(t)
	answerNode(h, func(method string, p map[string]any) (any, error) {
		if method == DeviceAssistantAside {
			return map[string]any{"session_id": "picked"}, nil // a node that picked its own id
		}
		return nil, errors.New("the node went away")
	})
	res, err := New(h).openAside(t.Context(), "box", "main1", asideRequest{Text: "hi"}, "en")
	if err != nil || res.SessionID != "picked" || !strings.Contains(res.SendError, "went away") {
		t.Fatalf("open: %+v %v", res, err)
	}
	if parent, side, _, _ := h.AsideParent(t.Context(), "box", "picked"); !side || parent != "main1" {
		t.Fatalf("the node's own id was not noted as a side chat of main1: %q %v", parent, side)
	}
}

// No copy (a Codex conversation): a new conversation on what the source runs on, told its record, linked to the
// conversation the node names.
func TestOpenWithoutACopy(t *testing.T) {
	h := newFakeHost(t)
	calls := answerNode(h, func(method string, _ map[string]any) (any, error) {
		if method == DeviceAssistantAside {
			return map[string]any{"record": "the record of main1", "launcher": "codex", "model": "m", "cwd": "/w",
				"permission_mode": "plan", "effort": "high", "config_dir": "/c", "parent": "thread1"}, nil
		}
		return nil, nil
	})
	res, err := New(h).openAside(t.Context(), "box", "main1", asideRequest{Text: "hi", ClientMsgID: "c2"}, "ja")
	if err != nil || res.SessionID != "new1" {
		t.Fatalf("open: %+v %v", res, err)
	}
	if len(h.started) != 1 {
		t.Fatalf("starts %+v", h.started)
	}
	p := h.started[0]
	if p.MachineID != "box" || p.Space != "health" || p.Cwd != "/w" || p.Launcher != "codex" || p.Model != "m" ||
		p.PermissionMode != "plan" || p.Effort != "high" || p.ConfigDir != "/c" || p.Origin != conversationhistory.OriginAside ||
		p.OriginRef != "main1" || p.ClientMsgID != "c2" || !strings.Contains(p.Text, "the record of main1") {
		t.Fatalf("start %+v", p)
	}
	got := calls()
	if len(got) != 2 || got[1].method != DeviceAssistantAsideLink || got[1].params["session_id"] != "new1" ||
		got[1].params["side_of"] != "thread1" {
		t.Fatalf("calls %v", got)
	}
}

// Promotion: only a side question the book knows reaches the node; the node must answer for the same conversation;
// the book is changed only after the node promoted it.
func TestPromote(t *testing.T) {
	h := newFakeHost(t)
	answer := "side1"
	calls := answerNode(h, func(_ string, p map[string]any) (any, error) {
		return map[string]string{"session_id": answer}, nil
	})
	New(h).Routes()
	promote := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side1/aside/promote", nil)
		r.SetPathValue("id", "side1")
		w := httptest.NewRecorder()
		h.Route(promotePattern)(w, r)
		return w
	}
	h.unreadable = true
	if w := promote(); w.Code != http.StatusConflict || len(calls()) != 0 {
		t.Fatalf("unreadable origins: %d %s, %d node calls", w.Code, w.Body.String(), len(calls()))
	}
	h.unreadable, answer = false, "other"
	if w := promote(); w.Code != http.StatusConflict || len(h.promoted) != 0 {
		t.Fatalf("another conversation promoted: %d %s %v", w.Code, w.Body.String(), h.promoted)
	}
	h.mu.Lock()
	h.visitors["side1"], answer = true, "side1" // a side chat of a visitor's conversation, or of one whose tree cannot be told
	h.mu.Unlock()
	if w := promote(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "aside_unsupported") || len(h.promoted) != 0 {
		t.Fatalf("a visitor's side chat promoted: %d %s %v", w.Code, w.Body.String(), h.promoted)
	}
	h.mu.Lock()
	delete(h.visitors, "side1")
	h.mu.Unlock()
	h.promoteErr = errors.New("the origins could not be saved")
	if w := promote(); w.Code == http.StatusOK {
		t.Fatalf("a failed save was acknowledged: %s", w.Body.String())
	}
	h.promoteErr = nil
	w := promote()
	var out map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || out["session_id"] != "side1" ||
		!slices.Equal(h.promoted, []string{"side1"}) {
		t.Fatalf("promotion: %d %s, promoted %v", w.Code, w.Body.String(), h.promoted)
	}
	if got := calls(); got[len(got)-1].method != "assistant.aside_promote" || got[len(got)-1].params["session_id"] != "side1" {
		t.Fatalf("node calls %v", got)
	}
}
