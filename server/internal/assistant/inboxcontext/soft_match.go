package inboxcontext

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var softURLRe = lazyre.New(`https?://[^\s<>"\x60]+`)

// SoftNormalize collapses whitespace and lowercases s for soft Inbox-to-task matching.
func SoftNormalize(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// SoftPhrase reports whether phrase appears in text as a whole normalized phrase,
// never as a substring inside a longer word or identifier.
func SoftPhrase(text, phrase string) bool {
	text, phrase = SoftNormalize(text), SoftNormalize(phrase)
	if phrase == "" {
		return false
	}
	for start := 0; start <= len(text); {
		i := strings.Index(text[start:], phrase)
		if i < 0 {
			return false
		}
		i += start
		end := i + len(phrase)
		before, after := true, true
		if i > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:i])
			before = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if end < len(text) {
			r, _ := utf8.DecodeRuneInString(text[end:])
			after = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if before && after {
			return true
		}
		start = end
	}
	return false
}

// SoftURLs returns non-bare HTTP(S) URLs with a non-root path found in text.
func SoftURLs(text string) []string {
	var out []string
	for _, u := range softURLRe.FindAllString(text, -1) {
		// A bare origin is not a discriminating URL.
		rest := u[strings.Index(u, "://")+3:]
		if i := strings.IndexByte(rest, '/'); i >= 0 && len(rest[i:]) > 1 {
			out = append(out, u)
		}
	}
	return out
}

// SoftSharedURL reports whether a and b share any discriminating URL.
func SoftSharedURL(a, b string) bool {
	urls := SoftURLs(a)
	for _, u := range SoftURLs(b) {
		if slices.Contains(urls, u) {
			return true
		}
	}
	return false
}

// SoftDistinct reports whether text has enough length and distinct alphanumeric characters
// to act as a discriminating message body.
func SoftDistinct(text string) bool {
	text = SoftNormalize(text)
	chars := map[rune]bool{}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			chars[r] = true
		}
	}
	return utf8.RuneCountInString(text) >= 32 && len(chars) >= 12
}

// SoftGroupPhrase reports whether group name appears in text ending at a line boundary
// or source-style delimiter, never inside a longer group name.
func SoftGroupPhrase(text, name string) bool {
	name = SoftNormalize(name)
	if name == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		line = SoftNormalize(line)
		for start := 0; start < len(line); {
			i := strings.Index(line[start:], name)
			if i < 0 {
				break
			}
			i += start
			tail := strings.TrimSpace(line[i+len(name):])
			// i18n-ignore: delimiters in source group names and user messages, not displayed text.
			if SoftPhrase(line, name) && (tail == "" || strings.ContainsRune(":,;.!?\"'[]()：，；。！？【】（）", []rune(tail)[0])) {
				return true
			}
			start = i + len(name)
		}
	}
	return false
}
