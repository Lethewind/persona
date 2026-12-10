package inboxcontext

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	MaxSuggestionLinks          = 5
	MaxSuggestionLinkURLBytes   = 2048
	MaxSuggestionLinkTitleRunes = 80
)

// ResolveSuggestionLinks validates, deduplicates, and caps structured artifact links
// submitted via inbox_suggest ("links" or "artifacts" alias). When no valid explicit
// link is supplied, it safely falls back to extracting up to 5 deduplicated https://
// links from the untruncated note and text (preserving Markdown link titles).
func ResolveSuggestionLinks(explicit, aliases []assistantwire.InboxSuggestionLink, text, note string) []assistantwire.InboxSuggestionLink {
	out := make([]assistantwire.InboxSuggestionLink, 0, MaxSuggestionLinks)
	seen := make(map[string]bool, MaxSuggestionLinks)

	add := func(title, rawURL string, httpsOnly bool) {
		if len(out) >= MaxSuggestionLinks {
			return
		}
		link, key, ok := normalizeSuggestionLink(title, rawURL, httpsOnly)
		if !ok || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, link)
	}

	for _, item := range explicit {
		add(item.Title, item.URL, false)
	}
	for _, item := range aliases {
		add(item.Title, item.URL, false)
	}
	if len(out) > 0 {
		return out
	}

	// Fallback: extract deduplicated https:// artifact links from untruncated note first, then text.
	for _, src := range []string{note, text} {
		if len(out) >= MaxSuggestionLinks {
			break
		}
		for _, cand := range extractHTTPSLinks(src) {
			add(cand.Title, cand.URL, true)
			if len(out) >= MaxSuggestionLinks {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeSuggestionLink(rawTitle, rawURL string, httpsOnly bool) (assistantwire.InboxSuggestionLink, string, bool) {
	uStr := strings.TrimSpace(rawURL)
	if uStr == "" || len(uStr) > MaxSuggestionLinkURLBytes || !utf8.ValidString(uStr) {
		return assistantwire.InboxSuggestionLink{}, "", false
	}
	for _, r := range uStr {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return assistantwire.InboxSuggestionLink{}, "", false
		}
	}
	parsed, err := url.Parse(uStr)
	if err != nil {
		return assistantwire.InboxSuggestionLink{}, "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if httpsOnly {
		if scheme != "https" {
			return assistantwire.InboxSuggestionLink{}, "", false
		}
	} else if scheme != "http" && scheme != "https" {
		return assistantwire.InboxSuggestionLink{}, "", false
	}
	if parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil {
		return assistantwire.InboxSuggestionLink{}, "", false
	}

	title := cleanLinkTitle(rawTitle)
	if title == "" {
		title = fallbackLinkTitle(parsed)
	}
	return assistantwire.InboxSuggestionLink{Title: title, URL: uStr}, canonicalLinkKey(parsed, uStr), true
}

func cleanLinkTitle(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsSpace(r) || r == '\u2028' || r == '\u2029' {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return clipRunes(strings.TrimSpace(b.String()), MaxSuggestionLinkTitleRunes)
}

func fallbackLinkTitle(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return clipRunes(host, MaxSuggestionLinkTitleRunes)
	}
	segs := strings.Split(p, "/")
	if len(segs) >= 2 {
		tail := segs[len(segs)-2] + "/" + segs[len(segs)-1]
		return clipRunes(host+"/"+tail, MaxSuggestionLinkTitleRunes)
	}
	return clipRunes(host+"/"+segs[0], MaxSuggestionLinkTitleRunes)
}

func canonicalLinkKey(u *url.URL, raw string) string {
	key := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	p := u.EscapedPath()
	if p == "/" {
		p = ""
	}
	key += p
	if u.RawQuery != "" {
		key += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		key += "#" + u.Fragment
	}
	if key == "" {
		return raw
	}
	return key
}

type textSpan struct {
	start int
	end   int
}

func extractHTTPSLinks(src string) []assistantwire.InboxSuggestionLink {
	if !strings.Contains(src, "https://") && !strings.Contains(src, "HTTPS://") {
		return nil
	}
	var out []assistantwire.InboxSuggestionLink
	var covered []textSpan

	// Pass 1: Markdown links [title](https://...) with balanced parentheses in URL.
	for i := 0; i < len(src); {
		openBr := strings.IndexByte(src[i:], '[')
		if openBr < 0 {
			break
		}
		start := i + openBr
		labelEnd := findClosingBracket(src, start)
		if labelEnd < 0 || labelEnd+1 >= len(src) || src[labelEnd+1] != '(' {
			i = start + 1
			continue
		}
		urlStart := labelEnd + 2
		urlEnd := findBalancedParenEnd(src, urlStart)
		if urlEnd < 0 {
			i = start + 1
			continue
		}
		rawTarget := strings.TrimSpace(src[urlStart:urlEnd])
		if strings.HasPrefix(rawTarget, "<") && strings.HasSuffix(rawTarget, ">") {
			rawTarget = strings.TrimSpace(rawTarget[1 : len(rawTarget)-1])
		}
		// Strip optional Markdown link title after whitespace inside (...).
		if sp := strings.IndexAny(rawTarget, " \t"); sp > 0 {
			rawTarget = rawTarget[:sp]
		}
		if hasHTTPSPrefix(rawTarget) {
			label := strings.TrimSpace(src[start+1 : labelEnd])
			out = append(out, assistantwire.InboxSuggestionLink{Title: label, URL: rawTarget})
			covered = append(covered, textSpan{start: start, end: urlEnd + 1})
			i = urlEnd + 1
			continue
		}
		i = start + 1
	}

	// Pass 2: bare https:// URLs outside captured Markdown links.
	lower := strings.ToLower(src)
	for i := 0; i < len(lower); {
		rel := strings.Index(lower[i:], "https://")
		if rel < 0 {
			break
		}
		start := i + rel
		if spanCovered(covered, start) {
			i = start + len("https://")
			continue
		}
		end := start + len("https://")
		for end < len(src) {
			r, size := utf8.DecodeRuneInString(src[end:])
			if isBareURLStopRune(r) {
				break
			}
			end += size
		}
		rawURL := trimTrailingURLPunct(src[start:end])
		if rawURL != "" {
			out = append(out, assistantwire.InboxSuggestionLink{URL: rawURL})
		}
		i = max(end, start+len("https://"))
	}
	return out
}

func hasHTTPSPrefix(s string) bool {
	return len(s) >= 8 && strings.EqualFold(s[:8], "https://")
}

func findClosingBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		case '\n', '\r':
			return -1
		}
	}
	return -1
}

func findBalancedParenEnd(s string, start int) int {
	depth := 1
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		case '\n', '\r':
			return -1
		}
	}
	return -1
}

func spanCovered(spans []textSpan, pos int) bool {
	for _, sp := range spans {
		if pos >= sp.start && pos < sp.end {
			return true
		}
	}
	return false
}

func isBareURLStopRune(r rune) bool {
	if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '`', '（', '）', '【', '】', '《', '》', '「', '」', '『', '』', '，', '。', '；', '！', '？', '、':
		return true
	}
	return false
}

func trimTrailingURLPunct(s string) string {
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		switch r {
		case '.', ',', ';', ':', '!', '?', ']', '}', '\'', '"':
			s = s[:len(s)-size]
		case ')':
			// Keep closing paren if balanced with an opening paren in the URL.
			if strings.Count(s, "(") >= strings.Count(s, ")") {
				return s
			}
			s = s[:len(s)-size]
		default:
			return s
		}
	}
	return s
}

func clipRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimSpace(s[:i])
		}
		n++
	}
	return s
}
