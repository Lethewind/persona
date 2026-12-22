package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

const (
	messagingOutboundIdentitySettingKey = "assistant.outbound_identity"

	maxMessagingOutboundBodyBytes = 64 << 10
	maxMessagingOutboundTextBytes = 16000
	maxMessagingOutboundClientLen = 128
	maxMessagingOutboundMentions  = 50
	maxMessagingMentionRefBytes   = 128
	maxMessagingMentionNameRunes  = 80
	maxMessagingSenderKeyBytes    = 200
)

var (
	// messagingRawAtTagRe rejects any raw <at ...> or </at> XML markup in
	// user-supplied text so untrusted markup can never smuggle <at user_id="all">
	// into lark-cli or leak raw XML to external plugins.
	messagingRawAtTagRe = lazyre.New(`(?i)<\s*/?\s*at(?:\s|/|>|$)`)
)

type messagingSendersResponse struct {
	Options       []proto.SenderOption `json:"options"`
	DefaultSender proto.SenderKey      `json:"default_sender,omitempty"`
}

type messagingOutboundRequest struct {
	SelectedSender proto.SenderKey                 `json:"selected_sender"`
	Text           string                          `json:"text"`
	ClientKey      string                          `json:"client_id"`
	Account        string                          `json:"account,omitempty"`
	ReplyTo        string                          `json:"reply_to,omitempty"`
	Thread         bool                            `json:"thread,omitempty"`
	Mentions       []connectorwire.OutboundMention `json:"mentions,omitempty"`
}

type messagingOutboundResponse struct {
	MessageRef      string                        `json:"message_ref,omitempty"`
	MessageRefAlias string                        `json:"message_id,omitempty"`
	Already         bool                          `json:"already,omitempty"`
	Outcome         connectorwire.OutboundOutcome `json:"outcome"`
	Connector       string                        `json:"connector,omitempty"`
	LedgerRow       int64                         `json:"ledger_row,omitempty"`
}

type messagingOutboundAuditStore interface {
	sendStore
	RecordSentAsUser(ctx context.Context, s db.SentAsUser) (int64, error)
}

type messagingSendStateReader interface {
	SendState(ctx context.Context, id string) (string, error)
}

type messagingOutboundSettlementStore interface {
	SetSentAsUserSettlement(ctx context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error
}

type messagingOutboundOutcomeStore interface {
	SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error
}

var (
	_ messagingOutboundAuditStore      = (*db.DB)(nil)
	_ messagingSendStateReader         = (*db.DB)(nil)
	_ messagingOutboundSettlementStore = (*db.DB)(nil)
	_ messagingOutboundOutcomeStore    = (*db.DB)(nil)
)

func (h *Manager) messagingOwnerOutboundIdentity(ctx context.Context) string {
	identity := "bot"
	if h.store != nil {
		var stored string
		if found, err := h.store.Setting(ctx, messagingOutboundIdentitySettingKey, &stored); err != nil {
			return ""
		} else if found {
			identity = stored
		}
	}
	if identity != "bot" && identity != "user" {
		return ""
	}
	return identity
}

func messagingOptionMatchesAccount(optionKey, account string) bool {
	if account == "" {
		return false
	}
	return optionKey == account || optionKey == "acct:"+account || strings.HasPrefix(optionKey, "acct:"+account+":")
}

// enforceMessagingCrossChannelThreadGuard marks cross-connector options
// disabled when replying inside a thread whose reply_to belongs to source, so
// GET /senders surfaces the disabled reason and POST /outbound rejects with
// 400 before claiming or recording a SentAsUser row.
func enforceMessagingCrossChannelThreadGuard(opts []assistantwire.InboxOutboundOption, source string, replyInThread bool, lang i18n.Lang) {
	if !replyInThread || source == "" {
		return
	}
	reason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
	for i := range opts {
		if opts[i].Connector != source && !opts[i].Disabled {
			opts[i].Disabled = true
			opts[i].UnavailableReason = reason
			opts[i].Hint = ""
		}
	}
}

// chooseMessagingDefaultSender selects the initial default sender for a
// messaging composer strictly without silent auto-promotion:
//   - larkcli honors ownerIdentity (never auto-promoting bot -> user).
//   - other sources lock to Connector==source and account (or the single
//     option of source when account is empty); if disabled or absent, never
//     silently switch to another account or to a bot.
func chooseMessagingDefaultSender(options []assistantwire.InboxOutboundOption, source, account, ownerIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	if source == "larkcli" {
		for _, opt := range options {
			if outboundvoice.IsBotInviteOption(opt) {
				continue
			}
			if opt.Connector == "larkcli" && opt.OptionKey == ownerIdentity && string(opt.Identity) == ownerIdentity {
				return opt.Key
			}
		}
		if ownerIdentity == "bot" {
			for _, opt := range options {
				if outboundvoice.IsBotInviteOption(opt) {
					continue
				}
				if opt.Identity == connectorwire.OutboundIdentityBot {
					return opt.Key
				}
			}
		}
		return ""
	}
	var sameConn []assistantwire.InboxOutboundOption
	for _, opt := range options {
		if opt.Connector == source && !outboundvoice.IsBotInviteOption(opt) {
			sameConn = append(sameConn, opt)
		}
	}
	if len(sameConn) == 0 {
		return ""
	}
	if account != "" {
		var matched []assistantwire.InboxOutboundOption
		for _, opt := range sameConn {
			if messagingOptionMatchesAccount(opt.OptionKey, account) {
				matched = append(matched, opt)
			}
		}
		if len(matched) == 1 {
			return matched[0].Key
		}
		return ""
	}
	if len(sameConn) == 1 {
		return sameConn[0].Key
	}
	return ""
}

func toMessagingProtoSenderOptions(options []assistantwire.InboxOutboundOption) []proto.SenderOption {
	if len(options) == 0 {
		return []proto.SenderOption{}
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitizeOutboundDisplay(opt.Label, maxOutboundLabelRunes),
			Detail:            sanitizeOutboundDisplay(opt.Detail, maxOutboundDetailRunes),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, maxOutboundReasonRunes),
			Hint:              sanitizeOutboundDisplay(opt.Hint, maxOutboundHintRunes),
		}
	}
	return out
}

func validateMessagingOutboundPath(r *http.Request) (source, convID string, ok bool) {
	if dotSegment(r.URL.EscapedPath()) {
		return "", "", false
	}
	rawSource := r.PathValue("source")
	rawID := r.PathValue("id")
	source = sanitizeOutboundCanonicalTarget(rawSource)
	convID = sanitizeOutboundCanonicalTarget(rawID)
	if source == "" || source != rawSource || len(source) > maxOutboundChannelBytes {
		return "", "", false
	}
	if convID == "" || convID != rawID {
		return "", "", false
	}
	return source, convID, true
}

func parseMessagingThreadParam(raw string) (bool, bool) {
	switch raw {
	case "", "0", "false":
		return false, true
	case "1", "true":
		return true, true
	default:
		return false, false
	}
}

// serveMessagingSenders handles
// GET /api/v1/messaging/{source}/conversations/{id}/senders.
func (h *Manager) serveMessagingSenders(w http.ResponseWriter, r *http.Request) {
	if !byUsersOwnHand(r.Context()) {
		writeErrCode(w, http.StatusForbidden, codeMessagingWriteNeedsDevice, errMessagingWriteNeedsDevice)
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	q := r.URL.Query()
	rawAccount := q.Get("account")
	account := ""
	if rawAccount != "" {
		account = sanitizeOutboundSourceAccount(rawAccount)
		if account == "" || account != rawAccount {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account parameter"))
			return
		}
	}
	rawReplyTo := q.Get("reply_to")
	replyTo := ""
	if rawReplyTo != "" {
		replyTo = sanitizeOutboundReplyTo(rawReplyTo)
		if replyTo == "" || replyTo != rawReplyTo {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to parameter"))
			return
		}
	}
	replyInThread, threadOK := parseMessagingThreadParam(q.Get("thread"))
	if !threadOK {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("thread must be 0 or 1"))
		return
	}
	if replyInThread && replyTo == "" {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("reply_to is required when thread is true"))
		return
	}
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	lang := i18n.OfWriter(w)
	res, err := h.outboundPrepare(i18n.With(r.Context(), lang), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   replyInThread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	enforceMessagingCrossChannelThreadGuard(res.Options, source, replyInThread, lang)
	writeJSON(w, messagingSendersResponse{
		Options:       toMessagingProtoSenderOptions(res.Options),
		DefaultSender: chooseMessagingDefaultSender(res.Options, source, account, ownerIdentity),
	})
}

type validatedMessagingMention struct {
	ref       string
	name      string
	larkCanon string
}

func sanitizeMessagingMentions(raw []connectorwire.OutboundMention) ([]validatedMessagingMention, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxMessagingOutboundMentions {
		return nil, errors.New("too many mentions")
	}
	out := make([]validatedMessagingMention, 0, len(raw))
	byRef := make(map[string]string, len(raw))
	byName := make(map[string]string, len(raw))
	for _, m := range raw {
		ref := sanitizeOutboundNoSpaceToken(m.Ref, maxMessagingMentionRefBytes)
		if ref == "" || ref != m.Ref {
			return nil, errors.New("invalid mention ref")
		}
		if m.Name == "" || strings.TrimSpace(m.Name) != m.Name || !utf8.ValidString(m.Name) ||
			strings.Contains(m.Name, "@") || utf8.RuneCountInString(m.Name) > maxMessagingMentionNameRunes ||
			hasUnsafeMessagingMentionName(m.Name) {
			return nil, errors.New("invalid mention name")
		}
		canon, isLark := validLarkCLIMentionRef(ref)
		dedupeKey := ref
		if isLark {
			dedupeKey = canon
		}
		if prevName, exists := byRef[dedupeKey]; exists {
			if prevName != m.Name {
				return nil, errors.New("conflicting mention names for ref")
			}
			continue
		}
		if prevRef, exists := byName[m.Name]; exists && prevRef != dedupeKey {
			return nil, errors.New("conflicting mention refs for name")
		}
		byRef[dedupeKey] = m.Name
		byName[m.Name] = dedupeKey
		vm := validatedMessagingMention{ref: ref, name: m.Name}
		if isLark {
			vm.larkCanon = canon
		}
		out = append(out, vm)
	}
	return out, nil
}

func hasUnsafeMessagingMentionName(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

var messagingXMLEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

func validLarkCLIMentionRef(raw string) (string, bool) {
	if strings.EqualFold(raw, "all") {
		return "all", true
	}
	if !strings.HasPrefix(raw, "ou_") || len(raw) < 4 || len(raw) > maxMessagingMentionRefBytes {
		return "", false
	}
	for _, ch := range raw[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return "", false
		}
	}
	return raw, true
}

func isMessagingEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func isMessagingCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isMessagingMentionLeadingBoundary(text string, atIdx int) bool {
	if atIdx <= 0 {
		return true
	}
	last := text[atIdx-1]
	if last < utf8.RuneSelf {
		return !isMessagingEmailLocalChar(last)
	}
	r, _ := utf8.DecodeLastRuneInString(text[:atIdx])
	if isMessagingCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

func isMessagingMentionBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if isMessagingCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '_' || r == '-')
}

type messagingRawLine struct {
	start int
	end   int
	body  string
}

func splitMessagingLines(text string) []messagingRawLine {
	var lines []messagingRawLine
	for start := 0; start < len(text); {
		i := start
		for i < len(text) && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		if i >= len(text) {
			lines = append(lines, messagingRawLine{start: start, end: len(text), body: text[start:]})
			break
		}
		next := i + 1
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			next = i + 2
		}
		lines = append(lines, messagingRawLine{start: start, end: next, body: text[start:i]})
		start = next
	}
	return lines
}

type messagingSpan struct {
	start int
	end   int
}

func parseMessagingFenceOpen(line string) (fenceChar byte, fenceLen int, ok bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	n := i - start
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[i:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isMessagingFenceClose(line string, fenceChar byte, fenceLen int) bool {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] == fenceChar {
		i++
	}
	if i-start < fenceLen {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i == len(line)
}

func matchMessagingHTTPSchemeLen(s string, idx int) int {
	rem := len(s) - idx
	if rem >= 8 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		(s[idx+4] == 's' || s[idx+4] == 'S') &&
		s[idx+5] == ':' && s[idx+6] == '/' && s[idx+7] == '/' {
		return 8
	}
	if rem >= 7 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		s[idx+4] == ':' && s[idx+5] == '/' && s[idx+6] == '/' {
		return 7
	}
	return 0
}

func isMessagingASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func indexMessagingCaseFoldCloseAt(s string, from int) int {
	for i := from; i+5 <= len(s); i++ {
		if s[i] == '<' && s[i+1] == '/' &&
			(s[i+2] == 'a' || s[i+2] == 'A') &&
			(s[i+3] == 't' || s[i+3] == 'T') &&
			s[i+4] == '>' {
			return i
		}
	}
	return -1
}

func scanNonFencedMessagingSpans(text string, chunkStart, chunkEnd int, dst []messagingSpan) []messagingSpan {
	if chunkEnd <= chunkStart {
		return dst
	}
	chunk := text[chunkStart:chunkEnd]
	noBacktickClose := map[int]int{}
	noGtFrom := -1
	noAtCloseFrom := -1

	for i := 0; i < len(chunk); {
		switch chunk[i] {
		case '`':
			ticks := 1
			for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
				ticks++
			}
			if endLine, failed := noBacktickClose[ticks]; failed && i < endLine {
				i += ticks
				continue
			}
			k := i + ticks
			found := -1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '`' {
					runLen := 1
					for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
						runLen++
					}
					if runLen == ticks && k > i+ticks {
						found = k + runLen
						break
					}
					k += runLen
					continue
				}
				k++
			}
			if found > 0 {
				dst = append(dst, messagingSpan{start: chunkStart + i, end: chunkStart + found})
				i = found
				continue
			}
			noBacktickClose[ticks] = k
			i += ticks

		case '[':
			depth := 1
			k := i + 1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '[' {
					if depth == 1 {
						depth = 2
					} else {
						depth = -1
						break
					}
				} else if chunk[k] == ']' {
					depth--
					if depth == 0 {
						break
					}
				}
				k++
			}
			if depth == 0 && k > i+1 && k+1 < len(chunk) && chunk[k+1] == '(' {
				urlStart := k + 2
				if schemeLen := matchMessagingHTTPSchemeLen(chunk, urlStart); schemeLen > 0 {
					schemeEnd := urlStart + schemeLen
					u := schemeEnd
					parenDepth := 0
					linkEnd := -1
					for u < len(chunk) {
						b := chunk[u]
						if b <= 0x20 || b == 0x7f || b == '<' || b == '>' {
							break
						}
						if b == '(' {
							if parenDepth == 0 {
								parenDepth = 1
							} else {
								break
							}
						} else if b == ')' {
							if parenDepth == 1 {
								parenDepth = 0
							} else {
								if u > schemeEnd {
									linkEnd = u + 1
								}
								break
							}
						}
						u++
					}
					if linkEnd > 0 {
						dst = append(dst, messagingSpan{start: chunkStart + i, end: chunkStart + linkEnd})
						i = linkEnd
						continue
					}
				}
			}
			i++

		case 'h', 'H':
			if schemeLen := matchMessagingHTTPSchemeLen(chunk, i); schemeLen > 0 {
				schemeEnd := i + schemeLen
				u := schemeEnd
				parenDepth := 0
				openParen := -1
				for u < len(chunk) {
					b := chunk[u]
					if b <= 0x20 || b >= 0x7f || b == '<' || b == '>' || b == '"' || b == '\'' || b == ',' || b == ';' || b == '!' {
						break
					}
					if b == '(' {
						if parenDepth == 0 {
							parenDepth = 1
							openParen = u
						} else {
							break
						}
					} else if b == ')' {
						if parenDepth == 1 {
							parenDepth = 0
							openParen = -1
						} else {
							break
						}
					}
					u++
				}
				if parenDepth > 0 && openParen >= schemeEnd {
					u = openParen
				}
				for u > schemeEnd && (chunk[u-1] == '.' || chunk[u-1] == '?' || chunk[u-1] == ':') {
					u--
				}
				if u > schemeEnd {
					dst = append(dst, messagingSpan{start: chunkStart + i, end: chunkStart + u})
					i = u
					continue
				}
			}
			i++

		case '<':
			if i+3 < len(chunk) &&
				(chunk[i+1] == 'a' || chunk[i+1] == 'A') &&
				(chunk[i+2] == 't' || chunk[i+2] == 'T') &&
				(chunk[i+3] == '>' || isMessagingASCIIWhitespace(chunk[i+3])) {
				openEnd := -1
				if noGtFrom < 0 || i+3 < noGtFrom {
					if rel := strings.IndexByte(chunk[i+3:], '>'); rel >= 0 {
						openEnd = i + 3 + rel
					} else {
						noGtFrom = i + 3
					}
				}
				if openEnd >= 0 {
					closeIdx := -1
					if noAtCloseFrom < 0 || openEnd+1 < noAtCloseFrom {
						closeIdx = indexMessagingCaseFoldCloseAt(chunk, openEnd+1)
						if closeIdx < 0 {
							noAtCloseFrom = openEnd + 1
						}
					}
					if closeIdx >= 0 {
						end := closeIdx + 5
						dst = append(dst, messagingSpan{start: chunkStart + i, end: chunkStart + end})
						i = end
						continue
					}
				}
			}
			i++

		default:
			i++
		}
	}
	return dst
}

func findMessagingProtectedSpans(text string) []messagingSpan {
	if text == "" {
		return nil
	}
	lines := splitMessagingLines(text)
	var spans []messagingSpan
	chunkStart := 0
	for i := 0; i < len(lines); {
		if fenceChar, fenceLen, ok := parseMessagingFenceOpen(lines[i].body); ok {
			j := i + 1
			for j < len(lines) && !isMessagingFenceClose(lines[j].body, fenceChar, fenceLen) {
				j++
			}
			if j < len(lines) {
				spans = scanNonFencedMessagingSpans(text, chunkStart, lines[i].start, spans)
				spans = append(spans, messagingSpan{start: lines[i].start, end: lines[j].end})
				chunkStart = lines[j].end
				i = j + 1
				continue
			}
		}
		i++
	}
	spans = scanNonFencedMessagingSpans(text, chunkStart, len(text), spans)
	return spans
}

// scanMessagingProseMentions performs a single-pass prose scan over text,
// skipping fenced code blocks, inline code spans, Markdown HTTP(S) links, bare
// HTTP(S) URLs, and email addresses. Only prose-matched mentions survive (never
// prepended). When emitLarkXML is true, valid ou_/all mentions become
// XML-escaped <at user_id="...">...</at> tags.
func scanMessagingProseMentions(text string, mentions []validatedMessagingMention, emitLarkXML bool) (string, []connectorwire.OutboundMention) {
	if len(mentions) == 0 || !strings.ContainsRune(text, '@') {
		return text, nil
	}
	candidates := append([]validatedMessagingMention(nil), mentions...)
	sort.SliceStable(candidates, func(i, j int) bool {
		return len(candidates[i].name) > len(candidates[j].name)
	})
	spans := findMessagingProtectedSpans(text)
	var (
		b       strings.Builder
		matched []connectorwire.OutboundMention
		seen    = map[string]struct{}{}
	)
	b.Grow(len(text))

	scanChunk := func(chunkStart, chunkEnd int) {
		for i := chunkStart; i < chunkEnd; {
			if text[i] == '@' && isMessagingMentionLeadingBoundary(text, i) {
				rest := text[i+1 : chunkEnd]
				hit := false
				for _, c := range candidates {
					if strings.HasPrefix(rest, c.name) && isMessagingMentionBoundary(text[i+1+len(c.name):]) {
						if emitLarkXML {
							if c.larkCanon != "" {
								b.WriteString(`<at user_id="` + c.larkCanon + `">` + messagingXMLEscaper.Replace(c.name) + `</at>`)
								if _, dup := seen[c.larkCanon]; !dup {
									seen[c.larkCanon] = struct{}{}
									matched = append(matched, connectorwire.OutboundMention{Ref: c.larkCanon, Name: c.name})
								}
							} else {
								b.WriteString(text[i : i+1+len(c.name)])
								if _, dup := seen[c.ref]; !dup {
									seen[c.ref] = struct{}{}
									matched = append(matched, connectorwire.OutboundMention{Ref: c.ref, Name: c.name})
								}
							}
						} else {
							b.WriteString(text[i : i+1+len(c.name)])
							if _, dup := seen[c.ref]; !dup {
								seen[c.ref] = struct{}{}
								matched = append(matched, connectorwire.OutboundMention{Ref: c.ref, Name: c.name})
							}
						}
						i += 1 + len(c.name)
						hit = true
						break
					}
				}
				if hit {
					continue
				}
			}
			b.WriteByte(text[i])
			i++
		}
	}

	pos := 0
	for _, sp := range spans {
		if sp.start > pos {
			scanChunk(pos, sp.start)
		}
		b.WriteString(text[sp.start:sp.end])
		pos = sp.end
	}
	if pos < len(text) {
		scanChunk(pos, len(text))
	}
	return b.String(), matched
}

func messagingOutboundRequestKey(source, convID, clientID string) string {
	sum := sha256.Sum256([]byte("messaging-outbound\x00" + source + "\x00" + convID + "\x00" + clientID))
	return "msgout:" + hex.EncodeToString(sum[:16])
}

// serveMessagingOutbound handles
// POST /api/v1/messaging/{source}/conversations/{id}/outbound.
// Strictly gated by refuseMessagingWrite (user's own signed-in device only),
// pre-prepare persistent receipt check, live server-side prepare whitelist
// validation, single-channel dispatch with zero fallback, and atomic
// SentAsUser + sent_messages settlement for recall parity.
func (h *Manager) serveMessagingOutbound(w http.ResponseWriter, r *http.Request) {
	if h.drQuarantined() {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeDRQuarantined, errors.New("manager is in disaster-recovery quarantine safe mode"))
		return
	}
	if refuseMessagingWrite(w, r) {
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	var in messagingOutboundRequest
	if err := decodeJSONBody(w, r, &in, maxMessagingOutboundBodyBytes); err != nil {
		writeBodyErr(w, err, errors.New("invalid outbound message body"))
		return
	}
	lang := i18n.OfWriter(w)
	selectedRaw := string(in.SelectedSender)
	if cleanSel := sanitizeOutboundNoSpaceToken(selectedRaw, maxMessagingSenderKeyBytes); cleanSel == "" || cleanSel != selectedRaw {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	if !utf8.ValidString(in.Text) || strings.TrimSpace(in.Text) == "" || len(in.Text) > maxMessagingOutboundTextBytes {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("text must be non-empty UTF-8 within 16000 bytes"))
		return
	}
	if messagingRawAtTagRe.MatchString(in.Text) {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("raw <at> markup is not allowed in outbound message text"))
		return
	}
	rawClientID := in.ClientKey
	clientID := sanitizeOutboundNoSpaceToken(rawClientID, maxMessagingOutboundClientLen)
	if clientID == "" || clientID != rawClientID {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("client_id is required"))
		return
	}
	account := ""
	if in.Account != "" {
		account = sanitizeOutboundSourceAccount(in.Account)
		if account == "" || account != in.Account {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account"))
			return
		}
	}
	replyTo := ""
	if in.ReplyTo != "" {
		replyTo = sanitizeOutboundReplyTo(in.ReplyTo)
		if replyTo == "" || replyTo != in.ReplyTo {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to"))
			return
		}
	}
	if in.Thread && replyTo == "" {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("reply_to is required when thread is true"))
		return
	}
	validatedMentions, err := sanitizeMessagingMentions(in.Mentions)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}

	st, ok := h.store.(messagingOutboundAuditStore)
	if !ok {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}

	requestKey := messagingOutboundRequestKey(source, convID, clientID)
	claimKey := "messaging-outbound:" + requestKey
	// Check existing persistent send receipt BEFORE running outboundPrepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" when a sender later becomes unavailable or changes.
	if sr, ok := h.store.(messagingSendStateReader); ok {
		prevState, stateErr := sr.SendState(r.Context(), claimKey)
		if stateErr != nil {
			writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
				"code":      assistantwire.CodeInboxSendUnrecorded,
				"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
				"delivered": "none",
				"retryable": true,
			})
			return
		}
		if prevState == db.SendStateDelivered {
			writeJSON(w, messagingOutboundResponse{
				Already: true,
				Outcome: connectorwire.OutboundOutcomeAlreadyDelivered,
			})
			return
		}
		if prevState != "" {
			writeErrorBody(w, http.StatusBadGateway, map[string]any{
				"code":      assistantwire.CodeAssistantInDoubt,
				"error":     i18n.T(lang, "rpc-errors.in_doubt"),
				"delivered": "unknown",
				"retryable": false,
			})
			return
		}
	}

	_, prepareMentions := scanMessagingProseMentions(in.Text, validatedMentions, false)
	// Live server-side whitelist verification before claiming send or calling transport.
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	prep, err := h.outboundPrepare(r.Context(), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		Text:            in.Text,
		Mentions:        prepareMentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   in.Thread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	enforceMessagingCrossChannelThreadGuard(prep.Options, source, in.Thread, lang)
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		if prep.Options[i].Key == in.SelectedSender {
			chosen = &prep.Options[i]
			break
		}
	}
	if chosen == nil || chosen.Disabled {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}

	sendText, survivingMentions := scanMessagingProseMentions(in.Text, validatedMentions, chosen.Connector == "larkcli")
	if len(sendText) > maxMessagingOutboundTextBytes {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("formatted message exceeds 16000 bytes"))
		return
	}

	state, err := st.ClaimSend(r.Context(), claimKey, "messaging", source+"/"+convID)
	if err != nil {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}
	if state == db.SendStateDelivered {
		writeJSON(w, messagingOutboundResponse{
			Already: true,
			Outcome: connectorwire.OutboundOutcomeAlreadyDelivered,
		})
		return
	}
	if state != "" {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}

	dispatchTarget := chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = convID
	}
	sendReplyTo := replyTo
	if chosen.Connector != source {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in outboundSend if ever reached.
		sendReplyTo = ""
	}
	accountScope := strings.TrimSpace(account)
	if accountScope == "" {
		accountScope = outboundvoice.ExtractOptionAccount(chosen.OptionKey)
	}
	if accountScope == "" {
		accountScope = "default"
	}
	p := principalOf(r.Context())
	marshal := func(v any) json.RawMessage { raw, _ := json.Marshal(v); return raw }
	targetMeta := map[string]string{
		"chat":          dispatchTarget,
		"identity":      string(chosen.Identity),
		"connector":     chosen.Connector,
		"account_scope": accountScope,
	}
	if kind, ok := connectorwire.TargetKindFromChatScope(chosen.ChatScope); ok {
		targetMeta["target_kind"] = string(kind)
	}
	if chosen.ResolvedTarget != "" {
		targetMeta["resolved_target"] = chosen.ResolvedTarget
	}
	if sendReplyTo != "" {
		targetMeta["reply_to"] = sendReplyTo
	}
	if in.Thread {
		targetMeta["reply_in_thread"] = "true"
		if sendReplyTo != "" {
			targetMeta["thread_id"] = sendReplyTo
		}
	}
	eventID := newSentEventID()
	through := map[string]string{
		"kind":              "user_direct",
		"surface":           "composer",
		"selected_sender":   string(chosen.Key),
		"outcome":           string(connectorwire.SendFactOutcomePending),
		"outbound_event_id": eventID,
		"boot_epoch":        outboundvoice.ProcessBootEpoch(),
		"claim_key":         claimKey,
	}
	origin := map[string]string{
		"device_id": p.ID,
	}
	auditText := cutRunes(cleanText(sendText), connector.SentTextMost)
	sentRow := db.SentAsUser{
		At:              sentLedgerNow(),
		Connector:       chosen.Connector,
		Action:          "message_send",
		Text:            auditText,
		Summary:         cutRunes(oneLine(cleanText(sendText)), sentSummaryMost),
		Target:          marshal(targetMeta),
		Origin:          marshal(origin),
		LetThrough:      marshal(through),
		OriginKind:      connectorwire.SentOriginDesktop,
		Authored:        proto.SentAuthoredOwner, // typed in the composer by the owner (#28305)
		OutboundEventID: connectorwire.OutboundEventID(eventID),
	}
	if strings.TrimSpace(auditText) != "" {
		sentRow.Lang = voicelint.DetectLanguage(auditText)
	}
	if chosen.Identity == connectorwire.OutboundIdentityUser &&
		chosen.ChatScope != connectorwire.OutboundChatScopeBotDM &&
		!outboundvoice.IsBotInviteOption(*chosen) &&
		!strings.EqualFold(chosen.OptionKey, string(connectorwire.OutboundIdentityBot)) &&
		!strings.HasPrefix(strings.ToLower(chosen.OptionKey), "bot:") {
		sentRow.PipelineVersion = connectorwire.SentVoicePipelineVersion
	}
	var (
		ledgerID int64
		existing bool
	)
	if is, ok := h.store.(sentIntentStore); ok {
		ledgerID, existing, err = is.RecordSentAsUserIntent(r.Context(), sentRow)
	} else {
		ledgerID, err = st.RecordSentAsUser(r.Context(), sentRow)
	}
	if err != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		_ = st.SettleSend(relCtx, claimKey, "")
		relCancel()
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}
	if existing {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		_ = st.SettleSend(relCtx, claimKey, db.SendStateUnknown)
		relCancel()
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	sentRow.ID = ledgerID
	releaseInFlight := outboundvoice.TrackInFlightSend(ledgerID)
	defer releaseInFlight()

	// Once transport begins, run to completion even if the caller disconnects
	// so audit and idempotency state stay consistent with external delivery.
	sendRes, sendErr := h.outboundSend(context.WithoutCancel(r.Context()), assistantwire.InboxOutboundSendParams{
		Connector:      chosen.Connector,
		OptionKey:      chosen.OptionKey,
		RequestKey:     requestKey,
		Channel:        source,
		Target:         dispatchTarget,
		ResolvedTarget: chosen.ResolvedTarget,
		Text:           sendText,
		Mentions:       survivingMentions,
		ReplyTo:        sendReplyTo,
		ReplyInThread:  in.Thread,
		AccountScope:   accountScope,
		ChatScope:      chosen.ChatScope,
	})

	auditOutcome := string(connectorwire.SendFactOutcomeOutcomeUnknown)
	sendState := db.SendStateUnknown
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if sendErr == nil {
		switch sendRes.Outcome {
		case connectorwire.OutboundOutcomeSent:
			auditOutcome = string(connectorwire.SendFactOutcomeSent)
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeAlreadyDelivered:
			auditOutcome = string(connectorwire.SendFactOutcomeAlreadyDelivered)
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeRefused:
			auditOutcome = string(connectorwire.SendFactOutcomeRefused)
			sendState = ""
		case connectorwire.OutboundOutcomeUnavailable:
			auditOutcome = string(connectorwire.SendFactOutcomeUnavailable)
			sendState = ""
		default:
			auditOutcome = string(connectorwire.SendFactOutcomeOutcomeUnknown)
			sendState = db.SendStateUnknown
		}
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	var (
		saveErr      error
		settledSeq   int64
		transitioned = true
	)
	if ss, ok := h.store.(sentSettlementSeqStore); ok {
		settledSeq, transitioned, saveErr = ss.SetSentAsUserSettlementSeq(saveCtx, ledgerID, auditOutcome, ref, recallAction, targetMerge)
	} else if ss, ok := h.store.(messagingOutboundSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, ledgerID, auditOutcome, ref, recallAction, targetMerge)
		settledSeq = ledgerID
	} else if os, ok := h.store.(messagingOutboundOutcomeStore); ok {
		saveErr = os.SetSentAsUserOutcome(saveCtx, ledgerID, auditOutcome)
		settledSeq = ledgerID
	}
	if saveErr != nil {
		h.logf("messaging outbound: settle audit row %d: %v", ledgerID, saveErr)
		_ = st.SettleSend(saveCtx, claimKey, db.SendStateUnknown)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	if settleErr := st.SettleSend(saveCtx, claimKey, sendState); settleErr != nil {
		h.logf("messaging outbound: settle send claim %s: %v", claimKey, settleErr)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	releaseInFlight()
	if transitioned {
		if len(targetMerge) > 0 {
			sentRow.Target = db.MergeSentAsUserTargetAddOnly(sentRow.Target, targetMerge)
		}
		sentRow.MessageRef = ref
		sentRow.SettledSeq = settledSeq
		through["outcome"] = auditOutcome
		sentRow.LetThrough = marshal(through)
		h.notifySendFact(sentRow, settledSeq)
	}

	if sendErr != nil {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	switch sendRes.Outcome {
	case connectorwire.OutboundOutcomeSent, connectorwire.OutboundOutcomeAlreadyDelivered:
		writeJSON(w, messagingOutboundResponse{
			MessageRef:      ref,
			MessageRefAlias: ref,
			Already:         sendRes.Outcome == connectorwire.OutboundOutcomeAlreadyDelivered,
			Outcome:         sendRes.Outcome,
			Connector:       chosen.Connector,
			LedgerRow:       ledgerID,
		})
	case connectorwire.OutboundOutcomeRefused:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_refused")
		}
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      "outbound_send_refused",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	case connectorwire.OutboundOutcomeUnavailable:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_unavailable")
		}
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      "outbound_send_unavailable",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	default:
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
	}
}
