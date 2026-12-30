package inboxvisibility

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, a conversation the Inbox started unless notInbox
// says otherwise, the Inbox's configuration (or the error reading it), and what the extension manager says of a tool.
type fakeHost struct {
	*platformtest.FakeBase
	notInbox     bool
	cfg          assistantwire.InboxConfig
	cfgErr       error
	sources      map[string]string // tool -> the source the extension manager resolves it to
	preflight    map[string]bool   // tool -> its provider declares the boundary's preflight
	argsBoundary map[string]bool   // tool -> the source enforces chat/thread argument limits
}

func (h *fakeHost) InboxConfigFresh(context.Context) (assistantwire.InboxConfig, error) {
	return h.cfg, h.cfgErr
}

func (h *fakeHost) IsInboxModelCall(context.Context, string, string, string) bool { return !h.notInbox }

func (h *fakeHost) ToolPreflight(name string) bool { return h.preflight[name] }

func (h *fakeHost) ToolSource(name string) (source string, visibilityArgs bool, ok bool) {
	source, ok = h.sources[name]
	if !ok {
		return "", false, false
	}
	if v, known := h.argsBoundary[name]; known {
		return source, v, true
	}
	return source, strings.HasPrefix(name, "larkcli_"), true
}

func newFake(t *testing.T, visibility *assistantwire.InboxVisibilityConfig) (*Component, *fakeHost) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), cfg: assistantwire.InboxConfig{Visibility: visibility},
		sources: map[string]string{}, preflight: map[string]bool{}}
	return New(h), h
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c, _ := newFake(t, nil)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
}

func TestToolClassifiesBuiltInAndExtensionTools(t *testing.T) {
	c, h := newFake(t, nil)
	h.sources["acme_search"] = "acme"
	h.sources["acme_blank"] = ""
	h.sources["larkcli_chats"] = "larkcli"
	for _, tc := range []struct {
		name, source, kind string
		generic, known     bool
	}{
		{"lark_messages", "lark", "messages", false, true},
		{"larkcli_chats", "larkcli", "chats", true, true},
		{"acme_search", "acme", "search", true, true},
		{"acme_blank", "", "", false, false},   // a source the manager resolves to nothing is no source
		{"other_search", "", "", false, false}, // the manager cannot resolve it
	} {
		source, kind, generic, _, known := c.Tool(tc.name)
		if source != tc.source || kind != tc.kind || generic != tc.generic || known != tc.known {
			t.Errorf("Tool(%q) = %q %q %v %v, want %q %q %v %v", tc.name, source, kind, generic, known,
				tc.source, tc.kind, tc.generic, tc.known)
		}
	}
}

func TestToolRefusalVetoesWhatTheBoundaryCannotShow(t *testing.T) {
	refused := func(t *testing.T, c *Component, name, args string) bool {
		t.Helper()
		res, ok := c.ToolRefusal(t.Context(), "m1", "s1", "", name, json.RawMessage(args))
		if ok != res.IsError {
			t.Fatalf("ToolRefusal(%s, %s) = %+v, %v: a refusal is an error result and only a refusal is", name, args, res, ok)
		}
		return ok
	}
	chats := &assistantwire.InboxVisibilityConfig{Chats: []string{"oc_excluded"}}
	t.Run("an excluded chat, a thread and a missing chat are refused", func(t *testing.T) {
		c, _ := newFake(t, chats)
		for _, args := range []string{`{"chat_id":"oc_excluded"}`, `{"chat_id":"oc_ok","thread":"th"}`, `{}`, `not json`} {
			if !refused(t, c, "lark_messages", args) {
				t.Errorf("lark_messages %s was not refused", args)
			}
		}
		if refused(t, c, "lark_messages", `{"chat_id":"oc_ok"}`) {
			t.Error("a chat the boundary does not exclude was refused")
		}
	})
	t.Run("all direct chats need the provider's preflight", func(t *testing.T) {
		c, h := newFake(t, &assistantwire.InboxVisibilityConfig{DirectChats: true})
		h.sources["larkcli_messages"] = "larkcli"
		if !refused(t, c, "larkcli_messages", `{"chat_id":"oc_any"}`) {
			t.Error("a named chat was read with no provider to verify it is a group")
		}
		h.preflight["larkcli_messages"] = true
		if refused(t, c, "larkcli_messages", `{"chat_id":"oc_any"}`) {
			t.Error("a provider that declares the preflight was refused")
		}
		if !refused(t, c, "larkcli_messages", `{"chat_id":"oc_any","thread":"omt_th"}`) {
			t.Error("a thread target is refused even when the provider preflights group types")
		}
	})
	t.Run("not an Inbox call, no boundary, another source", func(t *testing.T) {
		c, h := newFake(t, chats)
		h.notInbox = true
		if refused(t, c, "lark_messages", `{"chat_id":"oc_excluded"}`) {
			t.Error("a conversation the Inbox did not start was refused")
		}
		c, _ = newFake(t, nil)
		if refused(t, c, "lark_messages", `{"chat_id":"oc_excluded"}`) {
			t.Error("a call with no boundary configured was refused")
		}
		c, _ = newFake(t, &assistantwire.InboxVisibilityConfig{Sources: []string{"mail"}, Chats: []string{"oc_excluded"}})
		if refused(t, c, "lark_messages", `{"chat_id":"oc_excluded"}`) {
			t.Error("a source outside the boundary was refused")
		}
	})
	t.Run("an unreadable configuration fails closed", func(t *testing.T) {
		c, h := newFake(t, chats)
		h.cfgErr = errors.New("configuration unavailable")
		if !refused(t, c, "lark_messages", `{"chat_id":"oc_ok"}`) {
			t.Error("a read went ahead without the boundary's configuration")
		}
	})
}

func TestToolResultKeepsOnlyTheRowsTheBoundaryShows(t *testing.T) {
	raw := `{"messages":[` +
		`{"chat_id":"oc_visible","chat_type":"group","content":{"text":"VISIBLE"}},` +
		`{"chat_id":"oc_excluded","chat_type":"group","content":{"text":"EXCLUDED-BODY"}},` +
		`{"chat_id":"oc_direct","chat_type":"p2p","content":{"text":"DIRECT-BODY"}}` +
		`],"total":40,"summary":"SUMMARY","has_more":true}`
	call := func(c *Component, result proto.ToolResult) proto.ToolResult {
		return c.ToolResult(context.Background(), "m1", "s1", "", "lark_search", json.RawMessage(`{"query":"q"}`), result)
	}
	c, h := newFake(t, &assistantwire.InboxVisibilityConfig{Chats: []string{"oc_excluded"}, DirectChats: true})
	h.preflight["lark_search"] = true
	res := call(c, proto.TextResult(raw, false))
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("filtered result = %+v", res)
	}
	var page struct {
		Messages []json.RawMessage `json:"messages"`
		Total    int               `json:"total"`
		HasMore  bool              `json:"has_more"`
	}
	text := res.Content[0].Text
	if err := json.Unmarshal([]byte(text), &page); err != nil || len(page.Messages) != 1 || page.Total != 1 || !page.HasMore {
		t.Fatalf("filtered page = %s, %v", text, err)
	}
	for _, hidden := range []string{"EXCLUDED-BODY", "DIRECT-BODY", "SUMMARY"} {
		if strings.Contains(text, hidden) {
			t.Errorf("the model-facing result keeps %q: %s", hidden, text)
		}
	}

	h.preflight["lark_search"] = false
	if res := call(c, proto.TextResult(raw, false)); !res.IsError || res.Content[0].Text != inboxVisibilityUnverifiedResult {
		t.Errorf("a result no provider preflight vouches for = %+v", res)
	}

	h.notInbox = true
	if res := call(c, proto.TextResult(raw, false)); res.IsError || res.Content[0].Text != raw {
		t.Errorf("a conversation the Inbox did not start had its result changed: %+v", res)
	}
}

func TestDirectChatType(t *testing.T) {
	for _, tc := range []struct {
		chatType, chatMode string
		direct, known      bool
	}{
		{"p2p", "", true, true},
		{"", "direct", true, true},
		{"group", "", false, true},
		{"private", "topic", false, true},
		{"private", "", false, false},
		{"P2P", "group", true, true}, // a direct signal wins over a group one, so a conflict fails toward hiding
	} {
		direct, known := inboxVisibilityDirectChatType(tc.chatType, tc.chatMode)
		if direct != tc.direct || known != tc.known {
			t.Errorf("inboxVisibilityDirectChatType(%q, %q) = %v %v, want %v %v", tc.chatType, tc.chatMode, direct, known, tc.direct, tc.known)
		}
	}
}
