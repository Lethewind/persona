package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The conversation page (`chat`): on iOS a conversation row pushes it instead of answering a persona://tracks link.
// iPhone builds before the row-tap handoff (persona #18459) open a row's open_url in a web link card, where that link
// is an empty page titled "tracks", and a request does not say which build asks. The page shows the conversation's
// latest words and sends the owner's next message through the space's own routes (GET/POST
// /api/v1/assistant/tracks/{slug}/conversations/{id}/messages, spaces scope). A hub without those routes gets the
// conversation's title and a pointer to the sidebar, never an error page.

const (
	chatUI = "chat"
	// chatMessagesLimit is how many of the latest messages the page shows; chatTextMost bounds one message.
	chatMessagesLimit = 20
	chatTextMost      = 1500
	chatSendMost      = 8000
	chatRefreshAfter  = 30
	chatSendID        = "send"
	chatRefreshID     = "refresh"
	chatSidebarHint   = "需要实时进度、工具过程或审批卡片时，请在 Persona 页的侧边栏打开这个空间，再点这段对话。"
)

// chatState is the conversation the page shows, kept in the page's state.
type chatState struct {
	Slug    string `json:"s"`
	Session string `json:"i"`
	Machine string `json:"m,omitempty"`
	Title   string `json:"t,omitempty"`
}

func (st chatState) valid() bool {
	return validTrackLinkPart(st.Slug) && validTrackLinkPart(st.Session) && st.Slug != "health" &&
		(st.Machine == "" || validTrackLinkPart(st.Machine))
}

func decodeChatState(raw string) (chatState, bool) {
	var st chatState
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &st); err != nil {
		return chatState{}, false
	}
	return st, st.valid()
}

// chatPush is a conversation row's answer on iOS: the conversation page, titled with the conversation.
func chatPush(st chatState) *wire.ActionResult {
	return &wire.ActionResult{Push: &wire.Push{UI: chatUI, State: ext.EncodeState(st), Title: clipRunes(cmp.Or(st.Title, "对话"), tabTitleMost)}}
}

// ChatMessage is one of a conversation's words as the hub answers them.
type ChatMessage struct {
	Seq       int    `json:"seq"`
	At        string `json:"at"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ChatMessages is GET …/conversations/{id}/messages's answer.
type ChatMessages struct {
	Conversation Conversation  `json:"conversation"`
	Messages     []ChatMessage `json:"messages"`
}

func chatMessagesPath(slug, sid string) string {
	return "/api/v1/assistant/tracks/" + url.PathEscape(slug) + "/conversations/" + url.PathEscape(sid) + "/messages"
}

// ChatMessages reads a space conversation's latest words.
func (c *Client) ChatMessages(ctx context.Context, slug, sid string, limit int) (ChatMessages, error) {
	var out ChatMessages
	err := c.call(ctx, http.MethodGet, chatMessagesPath(slug, sid)+"?limit="+strconv.Itoa(limit), nil, &out)
	return out, err
}

// ChatSend sends the owner's message to a space conversation, once per id.
func (c *Client) ChatSend(ctx context.Context, slug, sid, text, id string) error {
	return c.call(ctx, http.MethodPost, chatMessagesPath(slug, sid), map[string]string{"text": text, "client_msg_id": id}, nil)
}

func (a *App) chatRender(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	c, err := a.current()
	if err != nil {
		return nil, err
	}
	return chatView(ctx, c, envOf(r), r.State, ""), nil
}

func (a *App) chatAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	c, err := a.current()
	if err != nil {
		return nil, err
	}
	st, ok := decodeChatState(r.State)
	if !ok {
		return &wire.ActionResult{View: chatView(ctx, c, envOf(r), r.State, "")}, nil
	}
	switch r.Action {
	case chatRefreshID:
		return &wire.ActionResult{View: chatView(ctx, c, envOf(r), r.State, "")}, nil
	case chatSendID:
		text := strings.TrimSpace(r.Values["text"])
		switch {
		case text == "":
			return notice("先写一条消息")
		case utf8.RuneCountInString(text) > chatSendMost:
			return notice(fmt.Sprintf("消息不能超过 %d 个字符", chatSendMost))
		}
		if err := c.ChatSend(ctx, st.Slug, st.Session, text, newSendID()); err != nil {
			if !notInSpace(err) && missingRoute(err) {
				return notice("这版 Hub 还不能在这里发消息。" + chatSidebarHint)
			}
			return notice(clipRunes("发送失败："+chatErrText(err), wire.StringMost))
		}
		a.cache.invalidateCount(st.Slug)
		return &wire.ActionResult{View: chatView(ctx, c, envOf(r), r.State, "已发送，回复生成后点「刷新」查看。"), Toast: "已发送"}, nil
	}
	return nil, fmt.Errorf("未知操作 %q", r.Action)
}

// chatView draws the conversation page for state raw: the latest words, a field and Send, and Refresh. note leads the
// page (what was just done). It never fails: what cannot be read is said on the page.
func chatView(ctx context.Context, c *Client, e env, raw, note string) *wire.View {
	st, ok := decodeChatState(raw)
	if !ok {
		return &wire.View{Title: "对话", State: raw, Sections: []wire.Section{{Items: []wire.Component{
			secondary("这段对话的信息不完整，请返回空间列表后重新打开。"),
		}}}}
	}
	v := &wire.View{Title: clipRunes(cmp.Or(st.Title, "对话"), wire.StringMost), State: raw}
	var head []wire.Component
	if note != "" {
		head = append(head, secondary(note))
	}
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := c.ChatMessages(rctx, st.Slug, st.Session, chatMessagesLimit)
	switch {
	case err != nil && notInSpace(err):
		head = append(head, secondary("这段对话已不在这个空间，或已被归档。请返回空间列表刷新。"))
		v.Sections = append(v.Sections, wire.Section{Items: head})
		return v
	case err != nil && missingRoute(err):
		head = append(head, secondary("这版 Hub 还不能在这里显示对话内容。请在 Persona 页的侧边栏打开这个空间，再点这段对话。"))
		v.Sections = append(v.Sections, wire.Section{Items: append(head, button(chatRefreshID, "刷新", nil))})
		return v
	case err != nil:
		head = append(head, secondary(clipRunes("暂时读不到这段对话："+chatErrText(err), wire.StringMost)))
		v.Sections = append(v.Sections, wire.Section{Items: append(head, button(chatRefreshID, "重试", nil))})
		return v
	}
	if t := strings.TrimSpace(out.Conversation.Title); t != "" {
		v.Title = clipRunes(t, wire.StringMost)
	}
	var words []wire.Component
	for _, m := range out.Messages {
		if c, ok := chatMessage(e, m); ok {
			words = append(words, c)
		}
	}
	if len(words) == 0 {
		words = append(words, wire.Component{Type: wire.ComponentEmpty, Title: "还没有消息"})
	}
	head = append(head, secondary(chatSidebarHint))
	v.Sections = append(v.Sections,
		wire.Section{Items: head},
		wire.Section{Title: fmt.Sprintf("最近 %d 条消息", len(out.Messages)), Items: words},
		wire.Section{Items: []wire.Component{
			{Type: wire.ComponentField, Name: "text", Label: "回复", Kind: wire.FieldKindMultiline, Placeholder: "写下要发给这段对话的消息"},
			{Type: wire.ComponentButton, Title: "发送", Action: &wire.Action{ID: chatSendID, Submit: true}},
			button(chatRefreshID, "刷新", nil),
		}},
	)
	v.RefreshAfter = chatRefreshAfter
	return v
}

// chatMessage is one message as markdown: who said it and when, then the words.
func chatMessage(e env, m ChatMessage) (wire.Component, bool) {
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return wire.Component{}, false
	}
	who := "Persona"
	if m.Role == "user" {
		who = "我"
	}
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(m.At)); err == nil {
		who += " · " + relativeTime(t, e.now, e.loc)
	}
	clipped := clipRunes(text, chatTextMost)
	if clipped != text || m.Truncated {
		clipped += "\n\n…（内容较长，完整内容请在侧边栏打开对话查看）"
	}
	return wire.Component{Type: wire.ComponentMarkdown, Text: clipRunes("**"+who+"**\n\n"+clipped, wire.StringMost)}, true
}

// notInSpace is the hub's 404 for a conversation that is not an open one of the space (a hub with the routes), as
// opposed to a hub without them.
func notInSpace(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusNotFound && strings.Contains(he.Message, "no such open conversation")
}

func chatErrText(err error) string {
	var he *HTTPError
	if errors.As(err, &he) {
		switch {
		case he.Status == http.StatusNotFound:
			return "这段对话已不在这个空间，或已被归档"
		case he.Status == http.StatusServiceUnavailable:
			return "助手所在电脑暂时离线"
		case he.Message != "":
			return he.Message
		}
		return http.StatusText(he.Status)
	}
	return err.Error()
}

func newSendID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "space-conv-" + hex.EncodeToString(b[:])
}
