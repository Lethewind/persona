package hubconn

// tools.go is the package's port of the assistant's Messages read tools from the built-in hub Remote
// (server/internal/modules/imessage/persona.go at the commit pinned in ../../port.json,
// S=7f4f1e1a3b): imessage_chats, imessage_read and imessage_search. The model sees the same names, descriptions
// and JSON schemas the built-in rendered (tools.json is the byte-for-byte rendered list recorded by the T16271-2
// parity writer and embedded with go:embed), the argument clamps are the same (chats default 30/max 100, read
// default 40/max 200, search default 20/max 50 and days default 365/max 3650), and the model-facing texts are the
// built-in's Chinese sentences with codes masked. Every read reaches the picked Mac through nodes.call with
// keep=contacts; the host's Hand-to-Persona gate answers not_handed, which becomes the built-in's exact
// errNotHanded sentence. The subscription catalog's short names route here through CatalogCall (catalog.go).

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessage"
	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The three assistant read-tool names, exactly the built-in readTools order. The catalog exposes them under the
// same names with the "imessage_" prefix trimmed.
const (
	toolChats  = imessagewire.ID + "_chats"
	toolRead   = imessagewire.ID + "_read"
	toolSearch = imessagewire.ID + "_search"
)

// errNotHandedText is the built-in's errNotHanded message (persona.go at S), answered by every read tool and by
// the inbox_things catalog tool while the host gate withholds Hand to Persona. It is a sentence for the model and
// the owner, never a code or a secret.
const errNotHandedText = "「信息」没有交给 Persona（设置 › 连接器 › 信息）"

//go:embed tools.json
var embeddedToolsJSON []byte

// embeddedTools is the rendered read-tool list tools.json carries, decoded once. The fixture is copied from the
// parity golden and tools_test pins the embed to that file byte for byte, so the decode cannot fail in practice.
var embeddedTools = mustDecodeTools(embeddedToolsJSON)

func mustDecodeTools(raw []byte) []wire.ConnectorTool {
	var tools []wire.ConnectorTool
	if err := json.Unmarshal(raw, &tools); err != nil {
		panic("hubconn: embedded tools.json is not a valid tool list: " + err.Error())
	}
	// The parity file is indented; the input schemas travel as RawMessage and would otherwise carry the fixture's
	// newlines into the one-JSON-object-per-line protocol frames. Compact them for the wire while the embedded
	// bytes themselves stay byte-identical to the parity golden.
	for i := range tools {
		var compact bytes.Buffer
		if err := json.Compact(&compact, tools[i].InputSchema); err == nil {
			tools[i].InputSchema = compact.Bytes()
		}
	}
	return tools
}

// ToolDefinitions is connector.tools.list's answer: the built-in's rendered read tools with their full
// "<connector id>_" names. The returned slice shares the decoded definitions; callers only read them.
func ToolDefinitions() []wire.ConnectorTool { return embeddedTools }

// ToolCall runs one read tool and returns both the model-facing text (connector.tools.call's Text) and the
// subscription JSON answer (the built-in CallJSON payload, served by connector.catalog.call for the same tool).
// Unknown tool names and invalid arguments are errors; a gated read returns the built-in errNotHanded sentence.
func (c *Conn) ToolCall(ctx context.Context, name string, args json.RawMessage) (string, json.RawMessage, error) {
	v, err := c.answerTool(ctx, name, args)
	if err != nil {
		return "", nil, err
	}
	var text string
	var data any
	switch v := v.(type) {
	case imessage.ChatsPage:
		text = c.chatsText(v)
		data = chatsData(v)
	case imessage.MessagesPage:
		text = c.messagesText(v)
		data = messagesData(v)
	case toolHits:
		text = c.hitsText(v.query, v.list)
		data = hitsData(v.list)
	default:
		return "", nil, fmt.Errorf("unknown tool %s", name)
	}
	out, err := json.Marshal(data)
	if err != nil {
		return "", nil, err
	}
	return text, out, nil
}

// toolHits is what imessage_search found, with the query the text echoes.
type toolHits struct {
	query string
	list  []imessage.Hit
}

// answerTool is the direct port of Remote.answer at S: parse the shared argument shape, clamp the limits, ask the
// Mac reader with keep=contacts, and map a node failure through the same Chinese explanation Remote used. The
// built-in checked its local Hand-to-Persona atomic here; the package has no switch because the host enforces it
// through the nodes.call not_handed gate, which toolReadError turns into the built-in's off sentence.
func (c *Conn) answerTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	var a struct {
		Chat   string `json:"chat"`
		Before string `json:"before"`
		Query  string `json:"query"`
		Limit  int    `json:"limit"`
		Days   int    `json:"days"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fmt.Errorf("arguments: %w", err)
		}
	}
	switch name {
	case toolChats:
		var page imessage.ChatsPage
		if err := c.read(ctx, imessagewire.MethodChats, map[string]any{
			"id": imessagewire.ID, "limit": clampLimit(a.Limit, 30, 100), "before": a.Before,
			"keep": imessage.KeepContacts,
		}, &page); err != nil {
			return nil, c.toolReadError(err)
		}
		return page, nil
	case toolRead:
		chat := strings.TrimSpace(a.Chat)
		if !imessagewire.ValidChat(chat) {
			return nil, errors.New("chat must be a conversation id from imessage_chats or imessage_search (imessage-<12 hex>)")
		}
		var page imessage.MessagesPage
		if err := c.read(ctx, imessagewire.MethodOlder, map[string]any{
			"id": imessagewire.ID, "chat": chat, "limit": clampLimit(a.Limit, 40, 200),
			"before": a.Before, "keep": imessage.KeepContacts,
		}, &page); err != nil {
			return nil, c.toolReadError(err)
		}
		return page, nil
	case toolSearch:
		if strings.TrimSpace(a.Query) == "" {
			return nil, errors.New("query is empty")
		}
		var res struct {
			Hits []imessage.Hit `json:"hits"`
		}
		if err := c.read(ctx, imessagewire.MethodSearch, map[string]any{
			"id": imessagewire.ID, "query": a.Query, "limit": clampLimit(a.Limit, 20, 50),
			"days": clampLimit(a.Days, 365, 3650), "keep": imessage.KeepContacts,
		}, &res); err != nil {
			return nil, c.toolReadError(err)
		}
		return toolHits{query: a.Query, list: res.Hits}, nil
	}
	return nil, fmt.Errorf("unknown tool %s", name)
}

// toolReadError maps a Mac read failure to the tool error the built-in returned: a not_handed gate is the
// Hand-to-Persona-off sentence (and clears the Inbox memory as SetAI(false) did); every other failure is the
// explained Chinese sentence Remote.answer wrapped with errors.New.
func (c *Conn) toolReadError(err error) error {
	if errors.Is(err, ErrNotHanded) {
		c.setHandedOff()
		return errors.New(errNotHandedText)
	}
	return errors.New(c.explain(err))
}

// clampLimit is the built-in clamp: a non-positive value takes the default; a positive one is capped at most (a
// small explicit limit such as read limit 5 is kept, as the parity golden records).
func clampLimit(n, def, most int) int {
	if n <= 0 {
		return def
	}
	return min(n, most)
}

func (c *Conn) when(t time.Time) string { return t.In(c.zone).Format("2006-01-02 15:04") }

// chatsText is the verbatim port of Remote.chatsText; c.name() is the picked Mac's display name (the built-in's
// c.machine constructor argument).
func (c *Conn) chatsText(page imessage.ChatsPage) string {
	if len(page.Chats) == 0 {
		return "没有会话。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s 上「信息」的会话，最新的在前：\n", c.name())
	for _, ch := range page.Chats {
		kind := "私聊"
		if ch.Group {
			var who []string
			for _, p := range ch.Members {
				who = append(who, shownPerson(p))
			}
			kind = "群聊（" + strings.Join(who, "、") + "）"
		} else if len(ch.Members) == 1 && ch.Members[0].Name != "" {
			kind = "私聊 " + ch.Members[0].Handle
		}
		fmt.Fprintf(&b, "- %s [%s] · %s · %s", ch.Name, ch.ID, kind, c.when(ch.Last))
		if ch.Unread > 0 {
			fmt.Fprintf(&b, " · 未读 %d", ch.Unread)
		}
		if ch.Preview != "" {
			prefix := ""
			if ch.FromMe {
				prefix = "我："
			}
			fmt.Fprintf(&b, "：%s%s", prefix, imessage.MaskCodes(ch.Preview))
		}
		b.WriteString("\n")
	}
	if page.More {
		fmt.Fprintf(&b, "（还有更早的：before=%s）\n", page.Before)
	}
	return strings.TrimSpace(b.String())
}

// messagesText is the verbatim port of Remote.messagesText.
func (c *Conn) messagesText(page imessage.MessagesPage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "会话「%s」[%s]，旧的在前：\n", page.Chat.Name, page.Chat.ID)
	if page.More {
		fmt.Fprintf(&b, "（还有更早的：before=%s）\n", page.Before)
	}
	for _, m := range page.Messages {
		fmt.Fprintf(&b, "[%s] %s：%s\n", c.when(m.At), messageWho(m), imessage.MaskCodes(lineText(m)))
	}
	if len(page.Messages) == 0 {
		b.WriteString("（没有消息）\n")
	}
	return strings.TrimSpace(b.String())
}

// hitsText is the verbatim port of Remote.hitsText.
func (c *Conn) hitsText(query string, hits []imessage.Hit) string {
	if len(hits) == 0 {
		return "没有找到含「" + query + "」的消息。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "含「%s」的消息，最新的在前：\n", query)
	for _, h := range hits {
		fmt.Fprintf(&b, "- [%s] 「%s」[%s] %s：%s\n", c.when(h.Message.At), h.Chat.Name, h.Chat.ID,
			messageWho(h.Message), imessage.MaskCodes(lineText(h.Message)))
	}
	return strings.TrimSpace(b.String())
}

// messageWho is who a listed or found message is from, as imessage_read and imessage_search name them: the group
// for an event, me, its sender, or the other side when the chat does not say who sent it.
func messageWho(m imessage.Message) string {
	switch {
	case m.Kind == "event":
		return "（群）"
	case m.FromMe:
		return "我"
	case m.Sender != nil:
		return shownPerson(*m.Sender)
	}
	return "对方"
}

// handleToolsCall serves the connector.tools.list / connector.tools.call protocol methods from Handle.
func (c *Conn) handleToolsList() (any, error) {
	return wire.ConnectorTools{Tools: ToolDefinitions()}, nil
}

func (c *Conn) handleToolsCall(ctx context.Context, params json.RawMessage) (any, error) {
	var p wire.ConnectorCallParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &ext.Error{Code: "invalid_params", Message: "tools.call: " + err.Error()}
		}
	}
	if !isReadToolName(p.Name) {
		// The hub only calls names tools.list declared; an unknown name is an unknown method on this surface, as
		// the slice spec fixes.
		return nil, ext.UnknownMethod("connector.tools.call")
	}
	text, _, err := c.ToolCall(ctx, p.Name, p.Args)
	if err != nil {
		return nil, err
	}
	return wire.ConnectorCallResult{Text: text}, nil
}

func isReadToolName(name string) bool {
	return name == toolChats || name == toolRead || name == toolSearch
}
