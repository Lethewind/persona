// Package capturetext holds the quick-capture text and sensitivity rules shared by the Core read plane
// (internal/assistant/captures: the GET list projection and the briefing lines) and the optional captures module
// (internal/modules/captures: the filed push). The redaction rule is product truth: a capture that carries an
// information category, or was never tagged, is sensitive and is named nowhere outside the list, appearing only as
// "1 capture". Keeping the one implementation here means the two planes can never drift.
//
// It is a pure leaf: only the standard library, the capture/wire contracts and the localization/text helpers.
//
//persona:layer library
package capturetext

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// NoteMax bounds how much of a capture the model reads, in characters.
const NoteMax = 2000

// TitleMax bounds a capture's title in a filed line.
const TitleMax = 60

// CategoryKindCapture is the info-category kind of a quick capture's tags; its ref is the capture id
// (assistant_captures). It is the same value as db.InfoCategoryCapture.
const CategoryKindCapture = "capture"

// Cats are a capture's information categories and whether it was tagged at all.
type Cats struct {
	cats   []string
	tagged bool
}

// NewCats builds the category projection for one capture.
func NewCats(cats []string, tagged bool) Cats { return Cats{cats: cats, tagged: tagged} }

// Categories are the kept (non-removed, normalized) categories.
func (c Cats) Categories() []string { return c.cats }

// Tagged reports whether the capture was tagged (a row exists, even with none).
func (c Cats) Tagged() bool { return c.tagged }

// Sensitive reports whether the capture is used as sensitive information outside the capture list: it carries a
// category, or it was not tagged (yet, or the tagging failed).
func (c Cats) Sensitive() bool { return len(c.cats) > 0 || !c.tagged }

// Note is what the model reads of c: its text and its link, cut at NoteMax characters.
func Note(c captureswire.Capture) string {
	note := strings.TrimSpace(strings.Join([]string{strings.TrimSpace(c.Text), strings.TrimSpace(c.URL)}, "\n"))
	if utf8.RuneCountInString(note) > NoteMax {
		note = string([]rune(note)[:NoteMax])
	}
	return note
}

// Line is how a filed capture is told outside the capture list (a push, a briefing): its title and its track's
// title (its slug when it has none), or only "1 capture" when it is sensitive.
func Line(l i18n.Lang, c captureswire.Capture, sorted assistantwire.CaptureSort, slug, trackTitle string, cats Cats) string {
	if cats.Sensitive() {
		return i18n.T(l, "assistant-captures.count", i18n.Args{"count": 1})
	}
	title := sorted.Title
	if title == "" {
		title = textfmt.Clip(textfmt.OneLine(Note(c)), TitleMax)
	}
	track := textfmt.OneLine(trackTitle)
	if track == "" {
		track = slug
	}
	return i18n.T(l, "assistant-captures.filed", i18n.Args{"track": track, "title": title})
}
