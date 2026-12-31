package botcard

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry/httpstatus"
)

// APIError is Feishu's {code, msg} for a failed call.
type APIError struct {
	Op   string
	Code int
	Msg  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("feishu %s: %d %s", e.Op, e.Code, e.Msg)
}

// Token-related codes: the token expired or is not valid any more; one fresh token and one retry fix it.
func TokenGone(code int) bool { return code == 99991663 || code == 99991664 || code == 99991661 }

// Refused: Feishu will not take this message however often it is sent (the card's content refused, content-audit
// rejection, the bot not in the chat or chat dissolved/muted/encrypted/disallowed, the recipient resigned/invalid/
// unreachable or cross-app mismatched, forwarding restricted, the topic missing, invalid reaction emoji_type, or the
// app missing a permission); sending it again cannot help.
func Refused(err error) bool {
	if RecipientInvalid(err) || SensitiveContentRejected(err) {
		return true
	}
	switch ErrorCode(err) {
	case 230099, 230025, 200621, 200830,
		230002, 230006, 230013, 230018, 230019, 230029, 230034, 230038, 230054, 230070, 230075, 230111, 231001, 232009,
		311176, 99991672, 99991679, 99992361:
		return true
	}
	return false
}

// RateLimited: Feishu refused the call for coming too often (230020: too many messages into one chat, or a message
// updated too often; 230429: the operation's frequency limit; 99991400: the app's rate limit; HTTP 429).
func RateLimited(err error) bool {
	switch ErrorCode(err) {
	case 230020, 230429, 99991400, http.StatusTooManyRequests:
		return true
	}
	if err != nil {
		text := err.Error()
		for i, code := range httpstatus.Codes(text) {
			if code == "429" && strings.HasSuffix(text[:i], "HTTP ") {
				return true
			}
		}
	}
	return false
}

// MessageGone: the message to update was withdrawn (230011) or deleted (230110).
func MessageGone(err error) bool {
	c := ErrorCode(err)
	return c == 230011 || c == 230110
}

// Transient: the call failed for a reason that may pass, so trying again later can work: Feishu gave no answer at all
// (the network, a timeout, the connection to the hub), it limited the rate, an identical request is already in flight
// (230049), a server failed (5xx) or the token had to be renewed. Any other answer is Feishu's word on that message or
// chat (deleted, past its edit period, not a card, not allowed) and will not change.
func Transient(err error) bool {
	if err == nil || Refused(err) {
		return false
	}
	c := ErrorCode(err)
	return c == 0 || c == 230049 || RateLimited(err) || c >= 500 && c < 600 || TokenGone(c)
}

// ChatRefused: Feishu said the bot cannot send into that chat: it is not in it (230002) or the chat was dissolved
// (232009). Nothing was sent. Also when the error came over the bus as text.
func ChatRefused(err error) bool {
	c := ErrorCode(err)
	return c == 230002 || c == 232009
}

// recipientInvalidCodeBoundary recognizes only permanent person-recipient failures in non-canonical wrappers. Word
// boundaries keep request/message ids containing these digits from becoming evidence; chat-wide 230002/232009 are not
// included because they do not prove that a person is gone or unreachable.
var recipientInvalidCodeBoundary = lazyre.New(`\b(?:311176|230006|230013)\b`)

// RecipientInvalid reports a permanent Feishu person-recipient failure: 311176 (the recipient is no longer active),
// 230006 or 230013 (the recipient cannot receive this message). Rate limits, 5xx, timeouts and unknown errors are never
// in this class. The classifier has no todo side effects; only the todo-bound Lark delivery path reports it upstream.
func RecipientInvalid(err error) bool { return RecipientInvalidCode(err) != 0 }

// RecipientInvalidCode is the exact permanent recipient code, including one recognized in a non-canonical wrapper.
func RecipientInvalidCode(err error) int {
	if err == nil {
		return 0
	}
	if code := ErrorCode(err); code != 0 {
		if code == 311176 || code == 230006 || code == 230013 {
			return code
		}
		return 0 // a structured non-recipient code wins over digits that happen to occur in its message
	}
	match := recipientInvalidCodeBoundary.FindString(err.Error())
	code, _ := strconv.Atoi(match)
	return code
}

const feishuErrorPrefix = "feishu "

func isFeishuPrefixWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// isValidFeishuOp reports whether op matches the Feishu client operation token format
// (empty for an unset APIError.Op, or 1..4 space-separated ASCII identifier words) so
// unrelated prose, URLs, ports, or multi-line text between "feishu " and ": " are rejected.
func isValidFeishuOp(op string) bool {
	if op == "" {
		return true
	}
	words := 0
	for i := 0; i < len(op); {
		if words >= 4 {
			return false
		}
		if i > 0 {
			if op[i] != ' ' {
				return false
			}
			i++
			if i >= len(op) {
				return false
			}
		}
		c := op[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
		i++
		for i < len(op) && op[i] != ' ' {
			c = op[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				return false
			}
			i++
		}
		words++
	}
	return words > 0
}

func parsePositiveASCIIInt(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ErrorCode is an APIError's code, also when it came over the bus as text ("feishu <op>: <code> <msg>" or nested
// inside "feishu <op>: HTTP <status>: feishu <op>: <code> <msg>"); 0 if none.
func ErrorCode(err error) int {
	var e *APIError
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return 0
	}
	msg := err.Error()
	nextColon := -1
	for pos := 0; pos < len(msg); {
		rel := strings.Index(msg[pos:], feishuErrorPrefix)
		if rel < 0 {
			return 0
		}
		idx := pos + rel
		afterPrefix := idx + len(feishuErrorPrefix)
		pos = afterPrefix
		if idx > 0 && isFeishuPrefixWordChar(msg[idx-1]) {
			continue
		}
		if nextColon < afterPrefix {
			c := strings.Index(msg[afterPrefix:], ": ")
			if c < 0 {
				return 0
			}
			nextColon = afterPrefix + c
		}
		op := msg[afterPrefix:nextColon]
		if !isValidFeishuOp(op) {
			continue
		}
		afterColon := msg[nextColon+2:]
		tok := afterColon
		if end := strings.IndexFunc(afterColon, unicode.IsSpace); end >= 0 {
			tok = afterColon[:end]
		}
		if n, ok := parsePositiveASCIIInt(tok); ok {
			return n
		}
	}
	return 0
}

// nonContentAPIError reports whether e is a Feishu delivery/access/rate-limit/audit/lifecycle error unrelated to the
// card or rich-text schema itself (e.g. bot not in chat 230002, chat dissolved 232009, chat muted 230018, topic
// missing 230019, message recalled/deleted/uneditable/invisible 230011/230110/230031/230050, invalid receive_id
// 230034, in-flight duplicate 230049, forwarding restricted 230070, invalid reaction emoji_type 231001, user
// resigned/unreachable or cross-app open_id 99992361, encrypted/restricted chat, content audit, rate limit
// 230020/230429/99991400, monthly quota 99991403, token expired, or missing permission).
func nonContentAPIError(e *APIError) bool {
	if ChatRefused(e) || MessageGone(e) || RateLimited(e) || TokenGone(e.Code) || isSensitiveAuditCode(e.Code) {
		return true
	}
	switch e.Code {
	case 230006, 230013, 230018, 230019, 230027, 230029, 230031, 230034, 230038, 230049, 230050, 230054, 230070, 230075, 230111, 231001, 311176, 99991403, 99991672, 99991679, 99992361:
		return true
	}
	return false
}

var invalidUserResourceErrCode = lazyre.New(`\berrcode:\s*100290\b`)

// InvalidUserResource reports whether err indicates a cross-app open_id mismatch (99992361) or a
// 230099 card creation error caused by an invalid user resource (ErrCode: 100290 or
// case-insensitive "invalid user resource").
func InvalidUserResource(err error) bool {
	if err == nil {
		return false
	}
	switch ErrorCode(err) {
	case 99992361:
		return true
	case 230099:
		msg := strings.ToLower(err.Error())
		return invalidUserResourceErrCode.MatchString(msg) || strings.Contains(msg, "invalid user resource")
	default:
		return false
	}
}

// notCardNeedles are the lower-cased message fragments that prove an update/PATCH target is not an
// interactive card. They cover Feishu's observed 230001 "This message is NOT a card" (a card send that
// degraded to rich text left a post/text message id tracked as the card), the 230001
// "Only interactive messages can be updated" wording and the older 230025 "card is not a card".
// A bare 230001 invalid-parameter answer without one of these is a content/parameter rejection, not
// a target-type one.
var notCardNeedles = []string{"not a card", "only interactive messages"}

// NotCard reports whether err proves the targeted message is not an interactive card, so a card
// PATCH can never succeed for that message id: the tracked id is a text/rich-text fallback. The
// type is fixed for the message, so stripping images or link buttons and retrying the PATCH cannot
// help; callers must not run content/button retries and must instead post a fresh card and rebind
// the new id. Matched on the error text so the classification survives the bus's canonical
// "feishu <op>: <code> <msg>" wrapping.
func NotCard(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range notCardNeedles {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// isNonContentInvalidParam reports whether a 230001 ("invalid request parameter") error clearly points at the target
// message/chat/recipient or message type rather than the card/post content payload.
func isNonContentInvalidParam(lowerMsg string) bool {
	for _, needle := range append(append([]string{}, notCardNeedles...), "message_id", "receive_id", "chat_id") {
		if strings.Contains(lowerMsg, needle) {
			return true
		}
	}
	return false
}

// CardRejected: Feishu refused a card's content or parameters (a field it does not take, invalid open_url/parameter
// validation, Markdown it cannot read, too large); the hub retries without link buttons or falls back to rich text.
// Non-content failures (not in chat, recalled/deleted, rate-limited, permissions, token expired) are strictly excluded.
func CardRejected(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	if nonContentAPIError(e) || NotCard(e) {
		return false
	}
	lowerMsg := strings.ToLower(e.Msg)
	switch e.Code {
	case 230099, 230025, 200621, 200830, 99992402:
		return true
	case 230001:
		return !isNonContentInvalidParam(lowerMsg)
	}
	return strings.Contains(lowerMsg, "card")
}

// PostRejected: Feishu refused a rich-text (post) fallback payload due to parameter/field validation or size limits,
// so the hub can degrade one last time to plain text. Card-only codes (230099/200621/200830) and non-content errors
// are excluded.
func PostRejected(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	if nonContentAPIError(e) || NotCard(e) {
		return false
	}
	lowerMsg := strings.ToLower(e.Msg)
	switch e.Code {
	case 230025, 99992402:
		return true
	case 230001:
		return !isNonContentInvalidParam(lowerMsg)
	}
	return strings.Contains(lowerMsg, "post") || strings.Contains(lowerMsg, "markdown")
}

// Content-audit and sensitive-content rejection codes from Feishu's open platform and tenant DLP:
//   - 230028: tenant content DLP / audit rejection (e.g. "ext=contain sensitive data: EMAIL_ADDRESS")
//   - 230022: sensitive content
//   - 11312:  messages do not pass the audit
//   - 11248:  message is sensitive
//   - 18054:  create message content fail (sensitive content)
//
// The same body is refused on every retry and even on the rich-text/plain fallbacks (they carry the
// same text), so callers must switch to a fixed content-free fallback card instead of retrying or
// re-sending the original body.
const (
	codeSensitiveAudit      = 230028
	codeSensitiveContent    = 230022
	codeAuditRejected       = 11312
	codeMessageSensitive    = 11248
	codeCreateContentFailed = 18054
)

func isSensitiveAuditCode(code int) bool {
	switch code {
	case codeSensitiveAudit, codeSensitiveContent, codeAuditRejected, codeMessageSensitive, codeCreateContentFailed:
		return true
	}
	return false
}

const sensitiveAuditCodePattern = `(?:230028|230022|11312|11248|18054)`

// sensitiveNetworkPortContext matches URLs (including IPv6 [addr] authorities with ports, paths,
// and query parameters), host:port / [ipv6]:port endpoints, and explicit "port N" phrases in
// lower-cased error text so transport failures on non-standard proxy or self-hosted ports
// (such as ":11312/", ":11248", ":18054", "[::1]:11312", "http://[::1]:11312/cb?code=11312", or
// "port 11312") are never misclassified as permanent Feishu content-audit rejections when
// ErrorCode(err) == 0.
var sensitiveNetworkPortContext = lazyre.New(
	`[a-z][a-z0-9+.-]*://(?:[^\s"'<>)\]\[]*\[[0-9a-f]*:[0-9a-f:.]+(?:%[a-z0-9._%-]+)?\][^\s"'<>)\]]*|[^\s"'<>)\]]+)` +
		`|\[[0-9a-f]*:[0-9a-f:.]+(?:%[a-z0-9._%-]+)?\]:\d+(?:/[^\s"'<>)\]]*)?` +
		`|(?:\d{1,3}\.){3}\d{1,3}:\d+(?:/[^\s"'<>)\]]*)?` +
		`|(?:^|[^a-z0-9_-])(?:tcp[46]?|udp[46]?)\s+(?:[^\s:]+)?:\d+` +
		`|(?:^|[^a-z0-9_.-])[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?:\d+/[^\s"'<>)\]]*` +
		`|(?:^|[^a-z0-9_.-])(?:[a-z0-9-]+\.)+[a-z0-9-]+:\d+(?:$|[^a-z0-9_-])` +
		`|(?:^|[^a-z0-9_-])port(?:\s*[:=]\s*|\s+\(?)\d+\)?(?:$|[^a-z0-9_-])`,
)

// sensitiveCodeBoundary matches Feishu content-audit / sensitive-content codes in lower-cased
// non-canonical wrapped text only when paired with an explicit error-code context:
//   - labeled codes: "code=11312", "code: 11248", "code 230028", "errcode 18054", "error_code=230022", `"code":11312`
//   - explicit error/err/audit wrappers: "upstream error: 11312 rejected", "content audit: 18054", "audit failed (11312)", "err=18054"
//   - parenthesized wrappers: "upstream (230022)", "status (11312)", "code (11248)", "feishu send (230022): ..."
//   - canonical-like Feishu/Lark wrappers not parsed by ErrorCode: "feishu send: 11312: ...", "lark reply: 18054: ..."
//
// Bare numeric tokens, opaque identifiers ("om_xxx230028xxx", "om_11312_abc", "req-11312"), and
// network ports / URL paths and queries are intentionally excluded.
var sensitiveCodeBoundary = lazyre.New(
	`(?:^|[^a-z0-9_.-])` +
		`(?:` +
		`["']?(?:(?:err(?:or)?|status)[ _-]?code|errcode|code|status)["']?(?:\s*[:=]\s*["']?|\s+)` + sensitiveAuditCodePattern + `["']?(?:$|[^a-z0-9_-])` +
		`|["']?(?:error|err|audit)["']?\s*=\s*["']?` + sensitiveAuditCodePattern + `["']?(?:$|[^a-z0-9_-])` +
		`|["'](?:error|err|audit)["']\s*:\s*["']?` + sensitiveAuditCodePattern + `["']?(?:$|[^a-z0-9_-])` +
		`|(?:error|err|audit)\s+` + sensitiveAuditCodePattern + `(?:$|[^a-z0-9_-])` +
		`|(?:upstream|(?:err(?:or)?|status)[ _-]?code|errcode|code|status|(?:error|err|audit)(?:\s+[a-z][a-z0-9_-]*){0,2}|(?:feishu|lark)(?:\s+[a-z][a-z0-9_-]*){0,3})\s*\(\s*` + sensitiveAuditCodePattern + `\s*\)` +
		`|(?:(?:error|err|audit)(?:\s+[a-z][a-z0-9_-]*){0,2}|(?:feishu|lark)(?:\s+[a-z][a-z0-9_-]*){0,3}):\s+(?:` + sensitiveAuditCodePattern + `(?:$|[^a-z0-9_-])|\(\s*` + sensitiveAuditCodePattern + `\s*\))` +
		`)`,
)

func containsAnySensitiveAuditDigits(s string) bool {
	return strings.Contains(s, "230028") ||
		strings.Contains(s, "230022") ||
		strings.Contains(s, "11312") ||
		strings.Contains(s, "11248") ||
		strings.Contains(s, "18054")
}

func hasUnstructuredSensitiveAuditCode(lowerMsg string) bool {
	if !containsAnySensitiveAuditDigits(lowerMsg) {
		return false
	}
	cleaned := sensitiveNetworkPortContext.ReplaceAllLiteralString(lowerMsg, " ")
	return sensitiveCodeBoundary.MatchString(cleaned)
}

// SensitiveContentRejected reports whether err is a Feishu content-audit / PII rejection class
// (230028, 230022, 11312, 11248, 18054), recognized from a structured APIError code or the
// canonical "feishu <op>: <code> ..." text (ErrorCode parses both), plus an explicit error-code
// context match when no structured code is present. The detector markers EMAIL_ADDRESS /
// "sensitive data" / "do not pass the audit" are matched case-insensitively so a future audit
// subtype with the same shape is still caught. Bare digit substrings, opaque IDs, and URL/network
// port numbers are intentionally NOT matched.
func SensitiveContentRejected(err error) bool {
	if err == nil {
		return false
	}
	code := ErrorCode(err)
	if isSensitiveAuditCode(code) {
		return true
	}
	msg := strings.ToLower(err.Error())
	if code == 0 && hasUnstructuredSensitiveAuditCode(msg) {
		return true
	}
	return strings.Contains(msg, "email_address") ||
		strings.Contains(msg, "contain sensitive data") ||
		strings.Contains(msg, "do not pass the audit")
}

type httpStatusCoder interface {
	HTTPStatus() int
}

// GatewayEmpty403 reports whether err is an HTTP 403 rejection carrying no Feishu business error
// code (ErrorCode(err) == 0), such as a gateway WAF block returning an empty 403 body. Both
// structured errors implementing HTTPStatus() int and canonical "HTTP 403" error text are
// recognized; any error carrying a non-zero Feishu business code (such as 99991672 missing
// permission) returns false.
func GatewayEmpty403(err error) bool {
	if err == nil || ErrorCode(err) != 0 {
		return false
	}
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		return sc.HTTPStatus() == http.StatusForbidden
	}
	text := err.Error()
	for i, code := range httpstatus.Codes(text) {
		if code == "403" && strings.HasSuffix(text[:i], "HTTP ") {
			return true
		}
	}
	return false
}

const (
	fullWidthLT = "\uFF1C" // i18n-ignore: literal delimiter for escaping mention markup
	fullWidthGT = "\uFF1E" // i18n-ignore: literal delimiter for escaping mention markup
	leftQuote   = "\u201C"
	rightQuote  = "\u201D"
)

func isLarkAtOpenAt(s string, i int) bool {
	if i+3 >= len(s) || s[i] != '<' || !strings.EqualFold(s[i+1:i+3], "at") {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i+3:])
	return r == '>' || r == '/' || unicode.IsSpace(r)
}

func larkAtCloseEnd(s string, i int) int {
	if i+4 >= len(s) || s[i] != '<' || s[i+1] != '/' || !strings.EqualFold(s[i+2:i+4], "at") {
		return -1
	}
	j := i + 4
	for j < len(s) {
		r, size := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsSpace(r) {
			break
		}
		j += size
	}
	if j < len(s) && s[j] == '>' {
		return j + 1
	}
	return -1
}

// NeutralizeLarkAtTags renders Feishu/Lark `<at ...>` and `</at>` mention tags inert by replacing
// their angle brackets with full-width brackets. Unlike HTML entities, full-width brackets cannot
// be decoded back into active mention tags on a later render pass, preventing model prose from
// triggering `@all` or unintended user mentions in plain-text fallbacks. Non-mention tags and
// unrelated text are left untouched, and the transform is idempotent.
func NeutralizeLarkAtTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if s[i] != '<' {
			i++
			continue
		}
		if isLarkAtOpenAt(s, i) {
			gt := -1
			for k := i + 3; k < len(s); k++ {
				if s[k] == '<' {
					break
				}
				if s[k] == '>' {
					gt = k
					break
				}
			}
			if b.Len() == 0 {
				b.Grow(len(s) + 16)
			}
			b.WriteString(s[last:i])
			b.WriteString(fullWidthLT)
			if gt >= 0 {
				b.WriteString(s[i+1 : gt])
				b.WriteString(fullWidthGT)
				i = gt + 1
			} else {
				b.WriteString(s[i+1 : i+3])
				i += 3
			}
			last = i
			continue
		}
		if end := larkAtCloseEnd(s, i); end > i {
			if b.Len() == 0 {
				b.Grow(len(s) + 16)
			}
			b.WriteString(s[last:i])
			b.WriteString(fullWidthLT)
			b.WriteString(s[i+1 : end-1])
			b.WriteString(fullWidthGT)
			i = end
			last = i
			continue
		}
		i++
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func larkAtTagsInLine(dst []string, line string, skipInlineCode bool) []string {
	for i := 0; i < len(line); {
		if skipInlineCode && line[i] == '`' && !escapedAt(line[:i]) {
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			if end := scanInlineCode(line, i); end > i {
				i = end
				continue
			}
			i += ticks
			continue
		}
		if line[i] == '<' {
			if isLarkAtOpenAt(line, i) {
				end := i + 3
				for end < len(line) && line[end] != '<' && line[end] != '>' {
					end++
				}
				if end < len(line) && line[end] == '>' {
					end++
				}
				dst = append(dst, strings.ToLower(line[i:end]))
				i = end
				continue
			}
			if end := larkAtCloseEnd(line, i); end > i {
				dst = append(dst, strings.ToLower(line[i:end]))
				i = end
				continue
			}
		}
		i++
	}
	return dst
}

func collectLarkAtTags(s string, activeOnly bool) []string {
	if !strings.Contains(s, "<") {
		return nil
	}
	var out []string
	lines := strings.Split(s, "\n")
	tracker := newMarkdownBlockTracker()
	for _, line := range lines {
		inCodeBlock := tracker.step(line)
		if activeOnly && inCodeBlock {
			continue
		}
		out = larkAtTagsInLine(out, line, activeOnly)
	}
	return out
}

func quoteInlineCodeLine(line string) string {
	if !strings.Contains(line, "`") {
		return line
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(line); {
		if line[i] != '`' || escapedAt(line[:i]) {
			i++
			continue
		}
		ticks := 0
		for i+ticks < len(line) && line[i+ticks] == '`' {
			ticks++
		}
		end := scanInlineCode(line, i)
		if end <= i {
			i += ticks
			continue
		}
		inner := line[i+ticks : end-ticks]
		if len(inner) >= 2 && inner[0] == ' ' && inner[len(inner)-1] == ' ' && strings.Trim(inner, " ") != "" {
			inner = inner[1 : len(inner)-1]
		}
		inner = strings.ReplaceAll(inner, "`", "'")
		inner = strings.ReplaceAll(inner, "\r", " ")
		if b.Len() == 0 {
			b.Grow(len(line) + 16)
		}
		b.WriteString(line[last:i])
		b.WriteString(leftQuote)
		b.WriteString(inner)
		b.WriteString(rightQuote)
		i = end
		last = i
	}
	if last == 0 {
		return line
	}
	b.WriteString(line[last:])
	return b.String()
}

// QuoteInlineCode replaces inline backtick code spans outside fenced and indented code blocks with
// curly quotation marks to recover from Feishu gateway empty-403 WAF rejections triggered by
// certain inline code snippets (such as shell commands). Returns (s, false) when no inline code
// changed or when the rewrite would alter the set of active or raw `<at>` mention tags.
func QuoteInlineCode(s string) (string, bool) {
	if !strings.Contains(s, "`") {
		return s, false
	}
	out := transformMarkdownLines(s, false, quoteInlineCodeLine)
	if out == s {
		return s, false
	}
	if !slices.Equal(collectLarkAtTags(s, true), collectLarkAtTags(out, true)) {
		return s, false
	}
	if !slices.Equal(collectLarkAtTags(s, false), collectLarkAtTags(out, false)) {
		return s, false
	}
	return out, true
}
