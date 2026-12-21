package outboundtext

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// WebBase is where the links to the hub's web app start: hub, the public_url the hub runs with now (its hello), when
// the hub sends one, else own, the copy the manager read from hub.json at its own start (an older hub sends none).
// The two differ when public_url changed and only the hub was started again, and the apps open as the hub's own
// only the links that start with the hub's (#36081). Surrounding space and a trailing "/" are dropped; "" when
// neither says.
func WebBase(hub, own string) string {
	if hub = strings.TrimRight(strings.TrimSpace(hub), "/"); hub != "" {
		return hub
	}
	return strings.TrimRight(strings.TrimSpace(own), "/")
}

// SameWebURL reports whether a and b refer to the same http(s) target after lowercasing scheme and
// host and ignoring a trailing slash on the path.
func SameWebURL(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	norm := func(u *url.URL) string {
		cp := *u
		cp.Scheme = strings.ToLower(cp.Scheme)
		cp.Host = strings.ToLower(cp.Host)
		cp.Path = strings.TrimRight(cp.Path, "/")
		cp.RawPath = strings.TrimRight(cp.RawPath, "/")
		return cp.String()
	}
	return norm(ua) == norm(ub)
}

// FeishuDocLink reports whether (host, path) targets a Feishu/Lark document, sheet, base, slide,
// mindnote, or wiki page.
func FeishuDocLink(host, path string) bool {
	if !strings.HasSuffix(host, ".feishu.cn") && !strings.HasSuffix(host, ".larksuite.com") && !strings.HasSuffix(host, ".larkoffice.com") {
		return false
	}
	for _, p := range []string{"/docx/", "/docs/", "/wiki/", "/sheets/", "/base/", "/mindnotes/", "/slides/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// LinkNamer names a link button by what it opens: a page of the hub's web app by the page, a
// Feishu document as one, or any other site by its hostname.
func LinkNamer(l i18n.Lang, web string) func(*url.URL) string {
	host := ""
	if w, err := url.Parse(strings.TrimSpace(web)); err == nil {
		host = strings.ToLower(w.Host)
	}
	return func(u *url.URL) string {
		if host != "" && strings.ToLower(u.Host) == host {
			p := u.Path
			switch {
			case strings.HasPrefix(p, "/persona/") || strings.HasPrefix(p, "/s/"):
				return i18n.T(l, "assistant-feishu_cards.link_conversation")
			case strings.HasPrefix(p, "/todos/"):
				return i18n.T(l, "assistant-feishu_cards.link_todo")
			case p == "/inbox" || strings.HasPrefix(p, "/inbox/"):
				return i18n.T(l, "assistant-feishu_cards.link_inbox")
			case p == "/kb" || strings.HasPrefix(p, "/kb/"):
				return i18n.T(l, "assistant-feishu_cards.link_knowledge")
			}
			return i18n.T(l, "assistant-feishu_cards.open_web")
		}
		site := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		if FeishuDocLink(site, u.Path) {
			return i18n.T(l, "assistant-feishu_cards.link_feishu_doc")
		}
		return i18n.T(l, "assistant-feishu_cards.link_site", i18n.Args{"site": site})
	}
}
