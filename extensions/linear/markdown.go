package main

import (
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// markdownLimit stays under the markdown component's 20,000 characters.
const markdownLimit = 19000

// checkedMarkdown returns text as markdown the app accepts: as written when the view checker
// takes it, else with its punctuation escaped (links and images then read as plain text).
func checkedMarkdown(text string) (string, bool) {
	text = strings.TrimSpace(clipText(text, markdownLimit))
	if text == "" {
		return "", false
	}
	for _, candidate := range []string{text, escapeMarkdown(text)} {
		v := wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentMarkdown, Text: candidate}}}}}
		if wire.CheckView(&v) == nil {
			return candidate, true
		}
	}
	return "", false
}

func escapeMarkdown(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < 128 && strings.ContainsRune("\\`*_{}[]()<>#+-.!|:~&\"'=/", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// richText is a description as one markdown component, or as text lines when it cannot be.
func richText(text string, most int) []wire.Component {
	if md, ok := checkedMarkdown(text); ok {
		return []wire.Component{{Type: wire.ComponentMarkdown, Text: md}}
	}
	return capComponents(textComponents(text), most)
}

func parseTime(ts string) time.Time {
	t, _ := time.Parse(time.RFC3339, ts)
	return t
}
