// Package textfmt is the small text formatting the hub and the assistant (internal/assistant, a process of its own)
// both write with, for people and for models: a clip or a cut, one line, how long ago, a short id, how an agent's
// session is named and its state. One copy that both import; neither imports the other.
//
//persona:layer library
package textfmt

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Clip is s cut to its first n runes plus an ellipsis; a string of at most n runes comes back as it is, without a copy.
func Clip(s string, n int) string { return textfmt.Clip(s, n) }

// ClipMiddle is s's first and last n runes with an ellipsis line between them: a last answer says what was done first
// and what is left last. Text of at most 2n runes comes back as it is.
func ClipMiddle(s string, n int) string {
	if utf8.RuneCountInString(s) <= 2*n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "\n…\n" + string(r[len(r)-n:])
}

// ClipBytes is s in at most maxBytes bytes of valid UTF-8: as it is when it fits, else cut at a rune boundary, trimmed
// and ended with an ellipsis (the ellipsis counted). A budget of 3 bytes or less leaves nothing.
func ClipBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return ""
	}
	n := maxBytes - 3
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}

// CutBytes is s in at most maxBytes bytes, cut at a rune boundary and without an ellipsis, for a field stored under a
// byte cap: a cut that split a rune would leave bytes Postgres refuses as invalid UTF-8. A string that fits comes back
// as it is, without a copy; a budget of 0 or less leaves nothing.
func CutBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := max(maxBytes, 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// Cut is s cut to its first n runes, without an ellipsis; a string of at most n runes comes back as it is, without a
// copy.
func Cut(s string, n int) string { return textfmt.Cut(s, n) }

// OneLine is s with every run of white space (line breaks among them) one space, trimmed.
func OneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// LogIdent is s as a log line's key=value field writes it: bare when it is an identifier (at most 128 letters, digits
// and ._:/@+-, or empty), quoted otherwise. An error report hides every quoted value as possibly the user's words
// (errreport.Scrubber), so an identifier such as a purpose or a model id stays readable there, while any other text,
// and anything that could pass for another field, stays quoted and hidden.
func LogIdent(s string) string {
	if len(s) > 128 || strings.ContainsFunc(s, func(r rune) bool {
		return !(r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:/@+-", r)))
	}) {
		return fmt.Sprintf("%q", s)
	}
	return s
}

// FirstNonEmpty is the first of s with more than white space in it, as given (not trimmed); "" when there is none.
func FirstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// FirstLine is the first line of s with text, without a Markdown heading's #s.
func FirstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(l, "# "))
		if l != "" {
			return l
		}
	}
	return ""
}

// Ago is how long ago t was, in words ("just now", "5 minutes ago"… in Chinese); "" for the zero time.
func Ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	default:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	}
}

// Short is an id's first 8 characters.
func Short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// validWebURLText is the same bounded URL shape the Assistant uses to extract links from prose.
var validWebURLText = lazyre.New(`https?://[^\s<>()\[\]"'，。；、）]+`)

// ValidWebURL returns raw trimmed when it is a well-formed http(s) URL with a non-empty host; "" otherwise.
func ValidWebURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" || validWebURLText.FindString(u) != u {
		return ""
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return u
	default:
		return ""
	}
}

// StateNames are the agent states (proto.State*) as the apps say them.
var StateNames = map[string]string{
	proto.StateNeedsYou: "需要你", proto.StateWorking: "工作中", proto.StateUnread: "完成未看", proto.StateIdle: "空闲",
	proto.StateOffline: "离线", proto.StateUnknown: "未知",
}

// AgentLabel is how an agent's session is named: its title (its directory's name while it has none), under its
// herdr space and slot.
func AgentLabel(s proto.Session) string {
	title := s.Title
	if title == "" || title == "Claude Code" {
		title = path.Base(s.Cwd)
	}
	if s.SpaceName != "" {
		slot := s.SlotName
		if slot == "" || slot == title {
			return s.SpaceName + " › " + title
		}
		return s.SpaceName + " › " + slot + "「" + title + "」"
	}
	return title
}
