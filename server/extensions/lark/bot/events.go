package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const eventMessageReceive = "im.message.receive_v1"

// messageEnvelope is the subset of the Feishu schema 2.0 event envelope the bot reads.
type messageEvent struct {
	Header struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderID struct {
				OpenID string `json:"open_id"`
			} `json:"sender_id"`
			SenderType string `json:"sender_type"`
		} `json:"sender"`
		Message struct {
			MessageID   string    `json:"message_id"`
			RootID      string    `json:"root_id"`
			ParentID    string    `json:"parent_id"`
			ThreadID    string    `json:"thread_id"`
			ChatID      string    `json:"chat_id"`
			ChatType    string    `json:"chat_type"`
			MessageType string    `json:"message_type"`
			Content     string    `json:"content"`
			Mentions    []mention `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

type mention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   struct {
		OpenID  string `json:"open_id"`
		UserID  string `json:"user_id"`
		UnionID string `json:"union_id"`
	} `json:"id"`
}

// handlePayload decodes and verifies one assembled event frame, hands accepted messages to the host and
// returns nil for every event the bot deliberately ignores. A non-nil error means the host did not confirm
// receipt, so the connection answers the platform with a failure code and Feishu redelivers.
func (s *Service) handlePayload(ctx context.Context, payload []byte) ([]byte, error) {
	var env messageEvent
	if err := json.Unmarshal(payload, &env); err != nil {
		// A frame we cannot decode cannot become a message; redelivery would repeat the same bytes.
		s.cfg.logf("lark bot: unreadable event: %v", err)
		return nil, nil
	}
	if env.Header.EventType == cardActionTrigger {
		return s.handleCardAction(ctx, payload)
	}
	if env.Header.EventType != eventMessageReceive {
		return nil, nil
	}
	if env.Header.AppID != s.cfg.appID {
		s.cfg.logf("lark bot: ignore event from another app")
		return nil, nil
	}

	m := env.Event.Message
	sender := env.Event.Sender.SenderID.OpenID
	if env.Event.Sender.SenderType != "user" || sender == "" {
		return nil, nil // only real people; apps and bots never enter the owner or guest path
	}
	if m.MessageID == "" || m.ChatID == "" {
		return nil, nil
	}
	if m.MessageType != "text" && m.MessageType != "post" {
		return nil, nil // images, files, merged forwards and other types are not text triggers yet
	}

	who, err := s.cfg.identity(ctx, "")
	if err != nil {
		return nil, err
	}
	ownerID := who.Owner
	if ownerID == "" {
		return nil, nil
	}
	botID, err := s.botOpenID(ctx)
	if err != nil {
		return nil, err
	}
	chatKind, topicID, topicRoot := routeChat(m.ChatType, m.ThreadID, m.RootID, m.MessageID)

	switch m.ChatType {
	case "p2p":
		if sender != ownerID || m.ChatID != who.Chat {
			return nil, nil // another person's private chat: no owner authority, no guest path for the bot DM
		}
	case "group":
		mustMention, enabled := who.Groups[m.ChatID]
		if sender != ownerID {
			mustMention, enabled = true, who.Visitors[m.ChatID]
		}
		if !enabled || mustMention && !mentionsBot(m.Mentions, botID) {
			return nil, nil
		}
	default:
		return nil, nil
	}

	text, err := extractText(m.MessageType, m.Content, m.Mentions)
	if m.ChatType == "group" {
		text = strings.TrimSpace(text)
		for _, mention := range m.Mentions {
			if name := strings.TrimSpace(mention.Name); name != "" && strings.HasPrefix(text, "@"+name) {
				rest := strings.TrimPrefix(text, "@"+name)
				if rest == "" || strings.TrimSpace(rest) != rest {
					text = strings.TrimSpace(rest)
				}
			}
		}
	}
	if err != nil || strings.TrimSpace(text) == "" {
		return nil, nil
	}

	isOwner := m.ChatType == "p2p" || sender == ownerID
	owner := isOwner
	msg := wire.ChannelMessage{
		ID:        m.MessageID,
		Text:      text,
		ChatID:    m.ChatID,
		ChatKind:  chatKind,
		TopicID:   topicID,
		TopicRoot: topicRoot,
		ReplyTo:   m.ParentID,
		Owner:     &owner,
	}
	if !isOwner {
		// Explicit false plus the guest descriptor is what old hosts still reject safely (blueprint 5.4, T7).
		msg.Guest = &wire.ChannelGuestIdentity{
			Version:   2,
			SenderID:  sender,
			ChatID:    m.ChatID,
			Trigger:   "mention",
			RequestID: m.MessageID,
		}
		if err := s.keepVisitor(ctx, who, msg); err != nil {
			return nil, err
		}
	}

	if err := s.receive(ctx, msg); err != nil {
		return nil, err
	}
	return nil, nil
}

func routeChat(chatType, threadID, rootID, messageID string) (kind, topicID, topicRoot string) {
	if chatType != "group" {
		return "direct", "", ""
	}
	if threadID != "" {
		topicRoot = messageID
		if rootID != "" && rootID != messageID {
			topicRoot = rootID
		}
		return "topic", threadID, topicRoot
	}
	if rootID != "" {
		return "group", "", rootID
	}
	return "group", "", messageID
}

func mentionsBot(mentions []mention, botID string) bool {
	for _, m := range mentions {
		if m.ID.OpenID == botID {
			return true
		}
	}
	return false
}

// extractText reads the text or rich-text content and replaces the platform's @_user_N placeholders with the
// mention names, so the host never sees internal keys.
func extractText(msgType, content string, mentions []mention) (string, error) {
	switch msgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(content), &body); err != nil {
			return "", err
		}
		return resolvePlaceholders(body.Text, mentions), nil
	case "post":
		return extractPostText(content, mentions)
	default:
		return "", fmt.Errorf("unsupported message type %q", msgType)
	}
}

type mentionRule struct {
	key         string
	replacement string
}

func isMentionTokenByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func resolvePlaceholders(text string, mentions []mention) string {
	return strings.TrimSpace(replacePlaceholders(text, mentions))
}

// replacePlaceholders rewrites mention keys in one left-to-right pass, preferring the longest whole-token
// match at each offset so shorter prefixes (such as @_user_1 vs @_user_10) never collide and substituted
// display names containing mention keys are never re-scanned.
func replacePlaceholders(text string, mentions []mention) string {
	if text == "" || len(mentions) == 0 {
		return text
	}
	rules := make([]mentionRule, 0, len(mentions))
	indexByKey := make(map[string]int, len(mentions))
	var firstBytes [256]bool
	for _, m := range mentions {
		if m.Key == "" {
			continue
		}
		replacement := ""
		if name := strings.TrimSpace(m.Name); name != "" {
			replacement = "@" + name
		}
		if idx, exists := indexByKey[m.Key]; exists {
			if rules[idx].replacement == "" && replacement != "" {
				rules[idx].replacement = replacement
			}
			continue
		}
		indexByKey[m.Key] = len(rules)
		rules = append(rules, mentionRule{key: m.Key, replacement: replacement})
		firstBytes[m.Key[0]] = true
	}
	if len(rules) == 0 {
		return text
	}
	// Longest keys first so a shorter prefix cannot shadow a longer mention key.
	slices.SortStableFunc(rules, func(a, b mentionRule) int {
		return len(b.key) - len(a.key)
	})

	var b strings.Builder
	done := 0
	for i := 0; i < len(text); {
		if !firstBytes[text[i]] {
			i++
			continue
		}
		matched := false
		for _, r := range rules {
			if text[i] != r.key[0] || !strings.HasPrefix(text[i:], r.key) {
				continue
			}
			if isMentionTokenByte(r.key[0]) && i > 0 && isMentionTokenByte(text[i-1]) {
				continue
			}
			end := i + len(r.key)
			if isMentionTokenByte(r.key[len(r.key)-1]) && end < len(text) && isMentionTokenByte(text[end]) {
				continue
			}
			if done == 0 {
				b.Grow(len(text))
			}
			b.WriteString(text[done:i])
			b.WriteString(r.replacement)
			done = end
			i = end
			matched = true
			break
		}
		if !matched {
			i++
		}
	}
	if done == 0 {
		return text
	}
	b.WriteString(text[done:])
	return b.String()
}

// extractPostText walks a post body: title first, then every paragraph's text, at, link, markdown
// and code_block nodes in order. Placeholders are resolved per text-bearing node so already-resolved
// display names on at nodes are never re-scanned.
func extractPostText(content string, mentions []mention) (string, error) {
	var raw struct {
		Title   string       `json:"title"`
		Content [][]postNode `json:"content"`
		ZhCN    *postBody    `json:"zh_cn"`
		EnUS    *postBody    `json:"en_us"`
		JaJP    *postBody    `json:"ja_jp"`
		Default *postBody    `json:"default"`
	}
	if err := json.Unmarshal([]byte(content), &raw); err != nil {
		return "", err
	}
	body := firstNonNil(raw.ZhCN, raw.EnUS, raw.JaJP, raw.Default)
	if body == nil && (raw.Title != "" || raw.Content != nil) {
		body = &postBody{Title: raw.Title, Content: raw.Content}
	}
	if body == nil {
		body = firstLocalePostBody(content)
	}
	if body == nil {
		// Unknown shape: keep every text-bearing node in deterministic order.
		return extractAnyText(content, mentions), nil
	}
	var parts []string
	if title := resolvePlaceholders(body.Title, mentions); title != "" {
		parts = append(parts, title)
	}
	for _, para := range body.Content {
		var line strings.Builder
		prevSpaced := false
		flushLine := func() {
			if t := strings.TrimSpace(line.String()); t != "" {
				parts = append(parts, t)
			}
			line.Reset()
			prevSpaced = false
		}
		for _, node := range para {
			switch node.Tag {
			case "text":
				appendPostSegment(&line, &prevSpaced, replacePlaceholders(node.Text, mentions), false)
			case "md":
				appendPostSegment(&line, &prevSpaced, replacePlaceholders(node.Text, mentions), true)
			case "at":
				appendPostSegment(&line, &prevSpaced, formatPostAt(node, mentions), true)
			case "a":
				appendPostSegment(&line, &prevSpaced, formatPostLink(node, mentions), true)
			case "code_block":
				if block := formatPostCodeBlock(node); block != "" {
					flushLine()
					parts = append(parts, block)
				}
			}
		}
		flushLine()
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), nil
}

type postBody struct {
	Title   string       `json:"title"`
	Content [][]postNode `json:"content"`
}

type postNode struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserName string `json:"user_name"`
	UserID   string `json:"user_id"`
	Language string `json:"language"`
}

func firstNonNil(bodies ...*postBody) *postBody {
	for _, b := range bodies {
		if b != nil {
			return b
		}
	}
	return nil
}

func firstLocalePostBody(content string) *postBody {
	var byLocale map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &byLocale); err != nil || len(byLocale) == 0 {
		return nil
	}
	keys := make([]string, 0, len(byLocale))
	for k := range byLocale {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		var candidate postBody
		if json.Unmarshal(byLocale[k], &candidate) == nil && (candidate.Title != "" || candidate.Content != nil) {
			return &candidate
		}
	}
	return nil
}

func lookupMentionName(uid string, mentions []mention) (string, bool) {
	for _, m := range mentions {
		if m.ID.OpenID == uid || m.ID.UserID == uid || m.ID.UnionID == uid || (m.Key != "" && m.Key == uid) {
			return strings.TrimSpace(m.Name), true
		}
	}
	return "", false
}

func formatPostAt(node postNode, mentions []mention) string {
	if name := strings.TrimSpace(node.UserName); name != "" {
		if clean := strings.TrimSpace(strings.TrimPrefix(name, "@")); clean != "" {
			return "@" + clean
		}
	}
	uid := strings.TrimSpace(node.UserID)
	if uid == "" {
		return ""
	}
	if strings.EqualFold(uid, "all") {
		return "@all"
	}
	if name, found := lookupMentionName(uid, mentions); found {
		if clean := strings.TrimSpace(strings.TrimPrefix(name, "@")); clean != "" {
			return "@" + clean
		}
		return ""
	}
	if clean := strings.TrimSpace(strings.TrimPrefix(uid, "@")); clean != "" {
		return "@" + clean
	}
	return ""
}

func formatPostLink(node postNode, mentions []mention) string {
	label := resolvePlaceholders(node.Text, mentions)
	href := strings.TrimSpace(node.Href)
	switch {
	case label != "" && href != "":
		if label == href {
			return href
		}
		return "[" + label + "](" + href + ")"
	case label != "":
		return label
	case href != "":
		return href
	default:
		return ""
	}
}

func formatPostCodeBlock(node postNode) string {
	code := strings.TrimRight(node.Text, "\r\n")
	if strings.TrimSpace(code) == "" {
		return ""
	}
	fenceLen, run := 3, 0
	for i := 0; i < len(code); i++ {
		if code[i] == '`' {
			run++
			fenceLen = max(fenceLen, run+1)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", fenceLen)
	lang := strings.ToLower(strings.TrimSpace(node.Language))
	return fence + lang + "\n" + code + "\n" + fence
}

func appendPostSegment(line *strings.Builder, prevSpaced *bool, seg string, spaced bool) {
	if seg == "" {
		return
	}
	if line.Len() > 0 && (*prevSpaced || spaced) {
		lastRune, _ := utf8.DecodeLastRuneInString(line.String())
		firstRune, _ := utf8.DecodeRuneInString(seg)
		if !unicode.IsSpace(lastRune) && !unicode.IsSpace(firstRune) &&
			!isPostOpeningPunct(lastRune) && !isPostClosingPunct(firstRune) {
			line.WriteByte(' ')
		}
	}
	line.WriteString(seg)
	*prevSpaced = spaced
}

func isPostOpeningPunct(r rune) bool {
	return unicode.Is(unicode.Ps, r) || unicode.Is(unicode.Pi, r) || r == '"' || r == '\''
}

func isPostClosingPunct(r rune) bool {
	if unicode.Is(unicode.Pe, r) || unicode.Is(unicode.Pf, r) {
		return true
	}
	switch r {
	case ',', '.', ':', ';', '!', '?', '"', '\'',
		'\u3001', '\u3002', '\uff0c', '\uff1a', '\uff1b', '\uff01', '\uff1f':
		return true
	default:
		return false
	}
}

// extractAnyText is the fallback for a post shape the decoder does not recognize: collect text-bearing nodes
// in deterministic key order.
func extractAnyText(content string, mentions []mention) string {
	var doc any
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return ""
	}
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if tag, _ := x["tag"].(string); tag != "" {
				node := postNode{Tag: tag}
				node.Text, _ = x["text"].(string)
				node.Href, _ = x["href"].(string)
				node.UserName, _ = x["user_name"].(string)
				node.UserID, _ = x["user_id"].(string)
				node.Language, _ = x["language"].(string)
				switch tag {
				case "text", "md":
					if t := resolvePlaceholders(node.Text, mentions); t != "" {
						texts = append(texts, t)
					}
				case "at":
					if t := formatPostAt(node, mentions); t != "" {
						texts = append(texts, t)
					}
				case "a":
					if t := formatPostLink(node, mentions); t != "" {
						texts = append(texts, t)
					}
				case "code_block":
					if t := formatPostCodeBlock(node); t != "" {
						texts = append(texts, t)
					}
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(x[k])
			}
		case []any:
			for _, vv := range x {
				walk(vv)
			}
		}
	}
	walk(doc)
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

var errReceiveTimeout = errors.New("channel.receive timed out")

func (s *Service) receive(ctx context.Context, m wire.ChannelMessage) error {
	recvCtx, cancel := context.WithTimeout(ctx, s.cfg.receiveTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.cfg.host.ChannelReceive(recvCtx, s.cfg.contribution, m)
	}()
	select {
	case err := <-done:
		return err
	case <-recvCtx.Done():
		if errors.Is(recvCtx.Err(), context.DeadlineExceeded) {
			return errReceiveTimeout
		}
		return recvCtx.Err()
	}
}
