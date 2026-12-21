package outboundvoice

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const OutboundFollowPeriod = 24 * time.Hour

var (
	// i18n-ignore: literal outward message data, not user-interface copy.
	outboundPromiseZH = lazyre.New(`(?:算完再同步|稍后给结果|补完统一同步|(?:我|我们)(?:会|将)(?:再)?(?:同步|给.{0,8}结果)|(?:^|[。！\n])\s*(?:会同步|稍后同步))`)
	outboundPromiseEN = lazyre.New(`(?i)\b(?:i|we)(?:'ll| will)\s+(?:send|share|post|provide|give|sync|update|follow up)\b.{0,100}\b(?:later|results?|update|tomorrow|within|in [0-9])\b`)
	outboundDuration  = lazyre.New(`(?i)\b(?:in|within)\s+([0-9]+)\s*(minutes?|hours?|days?|m|h|d)\b`)
	// i18n-ignore: literal deadline data.
	outboundDurationZH = lazyre.New(`([0-9]+)\s*(分钟|小时|天)(?:内|后)`)
	outboundTimestamp  = lazyre.New(`\b[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:Z|[+-][0-9]{2}:[0-9]{2})\b`)
	outboundClock      = lazyre.New(`\b([0-9]{1,2}):([0-9]{2})\b`)
)

// IsOutboundPromise reports whether text contains an unquoted, unfenced follow-up commitment.
func IsOutboundPromise(text string) bool {
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "`") {
			continue // quoted or fenced examples are not the sender's promise
		}
		if outboundPromiseZH.MatchString(line) || outboundPromiseEN.MatchString(line) {
			return true
		}
	}
	return false
}

// OutboundDeadline resolves the UTC deadline implied by text relative to now in loc.
func OutboundDeadline(text string, now time.Time, loc *time.Location) time.Time {
	if raw := outboundTimestamp.FindString(text); raw != "" {
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			return at.UTC()
		}
	}
	for _, re := range []*lazyre.Regexp{outboundDuration, outboundDurationZH} {
		if m := re.FindStringSubmatch(text); len(m) == 3 {
			n, err := strconv.Atoi(m[1])
			if err == nil && n > 0 && n <= 365*24*60 {
				unit := time.Hour
				switch strings.ToLower(m[2]) {
				case "m", "minute", "minutes", "分钟": // i18n-ignore: deadline data
					unit = time.Minute
				case "d", "day", "days", "天": // i18n-ignore: deadline data
					unit = 24 * time.Hour
				}
				if time.Duration(n) <= 365*24*time.Hour/unit {
					return now.Add(time.Duration(n) * unit).UTC()
				}
			}
		}
	}
	lower := strings.ToLower(text)
	tomorrow := strings.Contains(lower, "tomorrow") || strings.Contains(text, "明天") // i18n-ignore: deadline data
	today := strings.Contains(lower, "today") || strings.Contains(text, "今天")       // i18n-ignore: deadline data
	if m := outboundClock.FindStringSubmatch(text); (today || tomorrow) && len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		minute, _ := strconv.Atoi(m[2])
		if h < 24 && minute < 60 {
			local := now.In(loc)
			if tomorrow {
				local = local.AddDate(0, 0, 1)
			}
			return time.Date(local.Year(), local.Month(), local.Day(), h, minute, 0, 0, loc).UTC()
		}
	}
	return now.Add(OutboundFollowPeriod).UTC()
}

// OutboundID returns the 32-hex SHA-256 commitment identifier for (topic, delivery).
func OutboundID(topic, delivery string) string {
	sum := sha256.Sum256([]byte(topic + "\n" + delivery))
	return hex.EncodeToString(sum[:16])
}

// OutboundTopicURL builds a Feishu/Lark thread open applink URL.
func OutboundTopicURL(chat, thread, message string) string {
	q := url.Values{"open_chat_id": {chat}, "open_thread_id": {thread}}
	if message != "" {
		q.Set("message_id", message)
	}
	return "https://applink.feishu.cn/client/thread/open?" + q.Encode()
}

// OutwardURLTopic normalizes an HTTPS topic/receipt URL into a canonical topic key.
func OutwardURLTopic(raw string, linkRef func(string) (string, string)) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	if u.Host == "github.com" {
		if strings.Count(strings.Trim(u.EscapedPath(), "/"), "/") != 3 {
			return ""
		}
		if linkRef != nil {
			ref, kind := linkRef(raw)
			if kind == "issue" || kind == "pull_request" {
				return "github/" + ref
			}
		}
		return ""
	}
	if (u.Host == "applink.feishu.cn" || u.Host == "applink.larksuite.com") && u.Path == "/client/thread/open" {
		chat, thread := u.Query().Get("open_chat_id"), u.Query().Get("open_thread_id")
		if chat != "" && thread != "" {
			prefix := "lark-bot/"
			if u.Host == "applink.larksuite.com" {
				prefix = "lark/"
			}
			return prefix + chat + "/" + thread
		}
	}
	u.Fragment = ""
	return "url/" + u.String()
}

// OutboundDefinitelyRejectedRPCCode classifies a known RPC error code as a definitive pre-send
// rejection (rejected=true, known=true), an explicit uncertain state (rejected=false, known=true),
// or unknown (known=false).
func OutboundDefinitelyRejectedRPCCode(code string) (rejected, known bool) {
	switch code {
	case assistantwire.CodeInboxCannotReply, assistantwire.CodeInboxSourceUnavailable,
		assistantwire.CodeInboxSourceSignedOut, assistantwire.CodeInboxSendDenied,
		assistantwire.CodeInboxSendRateLimited, assistantwire.CodeInboxSendFailed,
		assistantwire.CodeInboxSendUnrecorded, assistantwire.CodeChatDenied:
		return true, true
	case assistantwire.CodeAssistantInDoubt:
		return false, true
	default:
		return false, false
	}
}

// ValidateOutwardAnnotation validates an explicit outward_reply receipt annotation and returns its
// canonical receipt ID and topic key.
func ValidateOutwardAnnotation(topicURL, sentURL, text string, sentAt time.Time, dueAt *time.Time, now time.Time, linkRef func(string) (string, string)) (receiptID, topic string, err error) {
	topic = OutwardURLTopic(topicURL, linkRef)
	receiptTopic := OutwardURLTopic(sentURL, linkRef)
	if topic == "" || receiptTopic == "" || strings.TrimSpace(text) == "" ||
		sentAt.IsZero() || sentAt.After(now.Add(time.Minute)) {
		return "", "", errors.New("outward_reply requires HTTPS topic_url and sent_url, exact text and a non-future RFC3339 sent_at")
	}
	if topic != receiptTopic {
		return "", "", errors.New("outward_reply sent_url must belong to the original topic")
	}
	if dueAt != nil && dueAt.IsZero() {
		return "", "", errors.New("outward_reply due_at must be an RFC3339 deadline")
	}
	return "receipt:" + OutboundID(topic, sentURL), topic, nil
}

// DecodeStrictJSON decodes raw into dst disallowing unknown fields and trailing tokens.
func DecodeStrictJSON(raw []byte, dst any, trailingErr string) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New(trailingErr)
	}
	return nil
}

// AppendReceipt preserves the original note, including indentation and trailing whitespace.
func AppendReceipt(notes, marker, text string) string {
	if notes == "" {
		return marker + "\n" + text
	}
	return notes + "\n\n" + marker + "\n" + text
}
