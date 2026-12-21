package assistant

import (
	"context"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Links to the web app and the buttons that open them, shared by cards, the briefing and the asks (moved out of feishu_cards.go, #13404).

// openButton opens the conversation in the web app the hub serves; nil (Card.Buttons leaves it out) when the hub has
// no http(s) address for it. Card links are documented for http(s) and AppLink
// only: a persona:// link (the iPhone app) might get the whole card refused, so it is not used.
func (s *Service) openButton(ctx context.Context, machine, session string) botcard.Button {
	_, web := s.openLink(ctx, machine, session)
	return s.openLinkButton(ctx, web)
}

// openLink is the conversation's page in the web app the hub serves (the app's home without a conversation) and what
// a link to it says; "" when the hub has no http(s) address for it.
func (s *Service) openLink(ctx context.Context, machine, session string) (label, web string) {
	st, _ := s.larkModule().StatusKept(ctx)
	web = outboundtext.WebBase(s.hello(ctx).PublicURL, st.PublicURL)
	if session != "" {
		web = sessionLink(web, machine, session, s.isAssistantConversation(ctx, machine, session))
	}
	if web == "" || strings.ContainsAny(web, " \t\r\n") {
		return "", ""
	}
	u, err := url.Parse(web)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", ""
	}
	return s.linkNamer(ctx)(u), web
}

// openLinkButton is the button that opens a page of the web app already built (sessionLink, todoLink), named by what
// it opens and opened in Feishu's sidebar on the desktop; nil for an empty or non-http(s) one, so a card never
// carries a dead empty link (#4073).
func (s *Service) openLinkButton(ctx context.Context, web string) botcard.Button {
	if web == "" || strings.ContainsAny(web, " \t\r\n") {
		return nil
	}
	u, err := url.Parse(web)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil
	}
	return botcard.PageBtn(s.linkNamer(ctx)(u), web)
}

// safeLinkButton is a labeled open_url button for web, nil when web is empty, contains whitespace, or is not http(s)
// with a non-empty hostname: card links are documented for http(s) only, so a dirty address never becomes a dead button.
func safeLinkButton(label, web string) botcard.Button {
	if web == "" || strings.ContainsAny(web, " \t\r\n") {
		return nil
	}
	if u, err := url.Parse(web); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil
	}
	return botcard.LinkBtn(label, web)
}

// todoPageButton builds a labeled open_url button for task id's page in the hub's web app (/todos/<id>, opening in
// Feishu's sidebar on desktop and directly on mobile) along with its canonical URL. Returns (nil, "") when id is empty
// or the hub has no valid http(s) public_url.
func (s *Service) todoPageButton(ctx context.Context, id string) (botcard.Button, string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ""
	}
	u := todoLink(s.webBase(ctx), id)
	if safeLinkButton("x", u) == nil {
		return nil, ""
	}
	return botcard.PageBtn(i18n.T(s.botLang(ctx), "assistant-feishu_cards.link_todo"), u), u
}

// linkNamer names a link's button by what it opens (botcard.RenderAnswerWith): a page of the hub's web app by the
// page, a Feishu document as one, any other site by its name.
func (s *Service) linkNamer(ctx context.Context) func(*url.URL) string {
	st, _ := s.larkModule().StatusKept(ctx)
	return outboundtext.LinkNamer(s.botLang(ctx), outboundtext.WebBase(s.hello(ctx).PublicURL, st.PublicURL))
}

// webBase is the hub's web app (hub.json's public_url) without the trailing slash, "" when the hub does not say:
// the hub's own, from its hello (#36081), else (an older hub) this manager's copy, read through feishu.status alone,
// which carries it whether the bot is on or not and, unlike feishuStatus, does not reconcile the bot's chat state.
func (s *Service) webBase(ctx context.Context) string {
	st := FeishuStatus{PublicURL: s.hello(ctx).PublicURL}
	if st.PublicURL == "" && s.appCall(ctx, AppFeishu, FeishuStatusGet, map[string]any{}, &st) != nil {
		return ""
	}
	return outboundtext.WebBase(st.PublicURL, "")
}

// sessionLink is a conversation's page in the web app at web; "" when web is.
func sessionLink(web, machine, session string, assistant bool) string {
	return deeplink.Web(web, sessionPath(machine, session, assistant))
}

// sessionPath is a conversation's path in the route table (docs/protocol/deep-links.md): a Persona conversation is
// /persona/<id>, an agent /s/<machine>/<id>.
func sessionPath(machine, session string, assistant bool) string {
	if assistant {
		return deeplink.Conversation(session)
	}
	return deeplink.Session(machine, session)
}

// todoLink is a todo's page in the web app at web (/todos/<id>), "" when web is.
func todoLink(web, id string) string {
	return deeplink.Web(web, deeplink.Todo(id))
}

func linkNamer(l i18n.Lang, web string) func(*url.URL) string {
	return outboundtext.LinkNamer(l, web)
}
