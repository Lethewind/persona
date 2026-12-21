package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// Reuse a recently minted DM view token briefly so bursts of cards (such as multi-piece answers)
	// do not churn hub bus calls while keeping every card's link close to its full TTL.
	botViewLinkReuseWindow = 5 * time.Minute
	botViewLinkMinRemain   = 3 * time.Hour
)

type botViewLinkCache struct {
	ownerOpenID string
	ownerChatID string
	pairedAt    time.Time
	token       string
	mintedAt    time.Time
	expiresAt   time.Time
}

type viewLinkMintReply struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

var cardMarkdownLinkRe = lazyre.New(`\]\((https?://[^\s()]+)\)`)

func isOwnerDM(set FeishuBotSettings, chatID string) bool {
	return set.Owner != nil && set.Owner.ChatID != "" && chatID == set.Owner.ChatID
}

// mintDMViewLink returns a short-lived read-only view token (jv_...) for owner DM cards.
// Returns "" if the hub is unreachable or does not support auth.view_link (older hubs fall back to plain links).
func (h *Manager) mintDMViewLink(ctx context.Context, owner *BotOwner) string {
	if owner == nil || owner.OpenID == "" || owner.ChatID == "" {
		return ""
	}
	now := h.bots.clock().UTC()
	h.bots.mu.Lock()
	c := h.bots.viewLink
	if c.token != "" && c.ownerOpenID == owner.OpenID && c.ownerChatID == owner.ChatID && c.pairedAt.Equal(owner.At) &&
		now.Sub(c.mintedAt) < botViewLinkReuseWindow && c.expiresAt.Sub(now) >= botViewLinkMinRemain {
		tok := c.token
		h.bots.mu.Unlock()
		return tok
	}
	h.bots.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var res viewLinkMintReply
	if err := h.callHub(callCtx, extwire.HubViewLinkMint, map[string]any{}, &res); err != nil || res.Token == "" {
		return ""
	}

	h.bots.mu.Lock()
	h.bots.viewLink = botViewLinkCache{
		ownerOpenID: owner.OpenID,
		ownerChatID: owner.ChatID,
		pairedAt:    owner.At,
		token:       res.Token,
		mintedAt:    now,
		expiresAt:   res.ExpiresAt,
	}
	h.bots.mu.Unlock()
	return res.Token
}

// decorateFeishuDMCard attaches a short-lived read-only view token to Persona Web links inside a
// card JSON string destined strictly for the paired owner's private DM. Never call for group chats.
func (h *Manager) decorateFeishuDMCard(ctx context.Context, set FeishuBotSettings, chatID, cardJSON string) string {
	if !isOwnerDM(set, chatID) || cardJSON == "" || h.cfg == nil {
		return cardJSON
	}
	base, ok := parsePersonaWebBase(h.publicURL())
	if !ok {
		return cardJSON
	}
	// Fast path: skip JSON decode and hub RPC when the card mentions no URL for this hub host.
	if !strings.Contains(strings.ToLower(cardJSON), strings.ToLower(base.Host)) &&
		!strings.Contains(strings.ToLower(cardJSON), strings.ToLower(url.QueryEscape(base.Host))) {
		return cardJSON
	}
	var doc any
	if err := json.Unmarshal([]byte(cardJSON), &doc); err != nil {
		return cardJSON
	}
	var token string
	mint := func() string {
		if token == "" {
			token = h.mintDMViewLink(ctx, set.Owner)
		}
		return token
	}
	if !rewriteCardNodeLinks(doc, base, mint) {
		return cardJSON
	}
	out, err := marshalCardNoEscape(doc)
	if err != nil {
		return cardJSON
	}
	return out
}

// decorateFeishuDMCardResponse attaches a short-lived read-only view token to any raw card inside
// a card callback response returned to the paired owner's private DM.
func (h *Manager) decorateFeishuDMCardResponse(ctx context.Context, set FeishuBotSettings, chatID string, raw json.RawMessage) json.RawMessage {
	if !isOwnerDM(set, chatID) || len(raw) == 0 || h.cfg == nil {
		return raw
	}
	base, ok := parsePersonaWebBase(h.publicURL())
	if !ok {
		return raw
	}
	lower := strings.ToLower(string(raw))
	if !strings.Contains(lower, strings.ToLower(base.Host)) &&
		!strings.Contains(lower, strings.ToLower(url.QueryEscape(base.Host))) {
		return raw
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return raw
	}
	cardObj, ok := resp["card"].(map[string]any)
	if !ok || cardObj["type"] != "raw" || cardObj["data"] == nil {
		return raw
	}
	var token string
	mint := func() string {
		if token == "" {
			token = h.mintDMViewLink(ctx, set.Owner)
		}
		return token
	}
	if !rewriteCardNodeLinks(cardObj["data"], base, mint) {
		return raw
	}
	out, err := marshalCardNoEscape(resp)
	if err != nil {
		return raw
	}
	return json.RawMessage(out)
}

func marshalCardNoEscape(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func parsePersonaWebBase(raw string) (*url.URL, bool) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return nil, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

func rewriteCardNodeLinks(node any, base *url.URL, mint func() string) bool {
	changed := false
	switch v := node.(type) {
	case map[string]any:
		if v["type"] == "open_url" {
			for _, field := range []string{"default_url", "pc_url", "ios_url", "android_url"} {
				if raw, ok := v[field].(string); ok && raw != "" {
					if next, ok := rewriteCardLink(raw, base, mint); ok {
						v[field] = next
						changed = true
					}
				}
			}
		}
		if mu, ok := v["multi_url"].(map[string]any); ok {
			for _, field := range []string{"url", "pc_url", "ios_url", "android_url"} {
				if raw, ok := mu[field].(string); ok && raw != "" {
					if next, ok := rewriteCardLink(raw, base, mint); ok {
						mu[field] = next
						changed = true
					}
				}
			}
		}
		if v["tag"] == "markdown" {
			if content, ok := v["content"].(string); ok && content != "" {
				if next, ok := rewriteCardMarkdownLinks(content, base, mint); ok {
					v["content"] = next
					changed = true
				}
			}
		}
		for _, child := range v {
			if rewriteCardNodeLinks(child, base, mint) {
				changed = true
			}
		}
	case []any:
		for _, item := range v {
			if rewriteCardNodeLinks(item, base, mint) {
				changed = true
			}
		}
	}
	return changed
}

func rewriteCardMarkdownLinks(md string, base *url.URL, mint func() string) (string, bool) {
	changed := false
	out := cardMarkdownLinkRe.ReplaceAllStringFunc(md, func(match string) string {
		// match is "](http...)"
		raw := match[2 : len(match)-1]
		next, ok := rewriteCardLink(raw, base, mint)
		if !ok {
			return match
		}
		changed = true
		return "](" + next + ")"
	})
	return out, changed
}

// rewriteCardLink rewrites either a direct Persona Web URL or a Feishu sidebar applink wrapping one.
func rewriteCardLink(raw string, base *url.URL, mint func() string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return raw, false
	}
	// Feishu desktop sidebar applink: https://applink.feishu.cn/client/web_url/open?mode=sidebar-semi&url=<escaped>
	if strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), "applink.feishu.cn") && u.Path == "/client/web_url/open" {
		q := u.Query()
		inner := q.Get("url")
		if inner == "" {
			return raw, false
		}
		nextInner, ok := attachViewTokenToPersonaURL(inner, base, mint)
		if !ok {
			return raw, false
		}
		q.Set("url", nextInner)
		u.RawQuery = q.Encode()
		return u.String(), true
	}
	return attachViewTokenToPersonaURL(raw, base, mint)
}

func attachViewTokenToPersonaURL(raw string, base *url.URL, mint func() string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, base.Scheme) || !strings.EqualFold(u.Host, base.Host) || u.User != nil {
		return raw, false
	}
	relPath := u.Path
	basePath := strings.TrimRight(base.Path, "/")
	if basePath != "" {
		if relPath == basePath {
			relPath = "/"
		} else if strings.HasPrefix(relPath, basePath+"/") {
			relPath = strings.TrimPrefix(relPath, basePath)
		} else {
			return raw, false
		}
	}
	if !personaViewablePath(relPath) {
		return raw, false
	}
	if u.Query().Has("token") {
		return raw, false
	}
	fragParams, err := url.ParseQuery(u.Fragment)
	if err == nil && fragParams.Has("token") {
		return raw, false
	}
	tok := mint()
	if tok == "" {
		return raw, false
	}
	if u.Fragment == "" {
		u.Fragment = "token=" + url.QueryEscape(tok)
	} else if err == nil {
		fragParams.Set("token", tok)
		u.Fragment = fragParams.Encode()
	} else {
		u.Fragment = u.Fragment + "&token=" + url.QueryEscape(tok)
	}
	return u.String(), true
}

func personaViewablePath(p string) bool {
	if p == "" || p == "/" {
		return true
	}
	for _, blocked := range []string{"/admin", "/api", "/share", "/share-assets", "/public-share", "/r", "/review-assets", "/public-review"} {
		if p == blocked || strings.HasPrefix(p, blocked+"/") {
			return false
		}
	}
	return true
}
