package minutesalgo

import (
	"cmp"
	"strconv"
	"strings"
)

// EscapeMarkdownLinkText escapes the square brackets of a link's text so a
// material title cannot break the Markdown link. It is a verbatim move of
// writers.escapeMarkdownLinkText.
func EscapeMarkdownLinkText(s string) string {
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	return s
}

// md is the pure minutes Markdown builder. Every word and callback comes from
// opts; the package stays free of i18n and IO.
type md struct {
	b         strings.Builder
	opts      RenderOptions
	refTitles map[int]string
}

func newMD(m *Minutes, opts RenderOptions) *md {
	titles := make(map[int]string, len(m.References))
	for _, ref := range m.References {
		if ref.N > 0 && ref.Title != "" {
			titles[ref.N] = ref.Title
		}
	}
	return &md{opts: opts, refTitles: titles}
}

func (w *md) at(sec float64) string { return w.opts.Clock(sec) }

// end ends an item's line, after its photo and/or shared-material citation.
func (w *md) end(photo, artifact int) {
	lb := w.opts.Labels
	if photo > 0 {
		w.b.WriteString(lb.Photo(photo))
	}
	if artifact > 0 {
		if title := w.refTitles[artifact]; title != "" {
			w.b.WriteString(lb.MaterialNamed(artifact, w.opts.Escape(title)))
		} else {
			w.b.WriteString(lb.Material(artifact))
		}
	}
	w.b.WriteByte('\n')
}

// head is the title, when, where and the attendees.
func (w *md) head(m *Minutes) {
	b := &w.b
	lb := w.opts.Labels
	b.WriteString("# " + w.opts.Escape(m.Title) + "\n\n- " + lb.When(m.When) + "\n")
	if m.Where != "" {
		b.WriteString("- " + lb.Where(w.opts.Escape(m.Where)) + "\n")
	}
	if len(m.Attendees) > 0 {
		names := make([]string, len(m.Attendees))
		for i, n := range m.Attendees {
			names[i] = w.opts.Escape(n)
		}
		b.WriteString("- " + lb.Attendees(strings.Join(names, lb.ListSep)) + "\n")
	}
}

// section is a heading over items, nothing without any.
func (w *md) section(title string, items []BuiltItem) {
	if len(items) == 0 {
		return
	}
	w.b.WriteString("\n## " + title + "\n\n")
	for _, x := range items {
		w.b.WriteString("- " + w.at(x.At) + w.opts.Escape(x.Text))
		w.end(x.Photo, x.Artifact)
	}
}

// tail is the action items, optionally the disagreements (legacy layout,
// before open questions), the open questions, any referenced material, and the
// partial note.
func (w *md) tail(m *Minutes, withDebates bool) {
	b := &w.b
	lb := w.opts.Labels
	if len(m.Actions) > 0 {
		b.WriteString("\n## " + lb.Actions + "\n\n")
		for _, a := range m.Actions {
			b.WriteString("- " + w.at(a.At))
			if a.Who != "" {
				b.WriteString(lb.Owner(w.opts.Escape(a.Who)))
			}
			b.WriteString(w.opts.Escape(a.What))
			if by := cmp.Or(a.By, a.DueDate); by != "" {
				b.WriteString(lb.By(w.opts.Escape(by)))
			}
			w.end(a.Photo, a.Artifact)
		}
	}
	if withDebates {
		w.debates(m.Debates)
	}
	w.section(lb.Open, m.Open)
	w.references(m.References)
	if m.Partial {
		b.WriteString("\n> " + lb.Partial + "\n")
	}
	if m.MaterialsTruncated {
		b.WriteString("\n> " + lb.MaterialsTruncated + "\n")
	}
}

func (w *md) debates(list []StoredDebate) {
	RenderDebatesMarkdown(&w.b, list, w.opts.Debate)
}

func (w *md) references(refs []MinutesReference) {
	if len(refs) == 0 {
		return
	}
	b := &w.b
	lb := w.opts.Labels
	b.WriteString("\n## " + lb.References + "\n\n")
	for _, ref := range refs {
		label := cmp.Or(ref.Title, ref.URL, lb.Material(ref.N))
		b.WriteString("- [M" + strconv.Itoa(ref.N) + "] ")
		if ref.URL != "" {
			b.WriteString("[" + EscapeMarkdownLinkText(w.opts.Escape(label)) + "](" + ref.URL + ")")
		} else {
			b.WriteString(w.opts.Escape(label))
		}
		if ref.Sharer != "" {
			b.WriteString(lb.Who(w.opts.Escape(ref.Sharer)))
		}
		if ref.UnreadableReason != "" {
			b.WriteString(" — " + lb.MaterialUnreadable(w.opts.Escape(ref.UnreadableReason)))
		}
		b.WriteByte('\n')
	}
}

// RenderMinutes renders the legacy minutes.md: the title block, points,
// decisions, actions, disagreements, open questions, references and the
// truncation notes. An item citing a photo ends with its number. The host
// supplies the translated words and the identity escape. It is a verbatim
// move of writers.renderMinutesWith's non-overview branch.
func RenderMinutes(m *Minutes, opts RenderOptions) string {
	w := newMD(m, opts)
	w.head(m)
	section := func(title string, items []BuiltPoint) {
		if len(items) == 0 {
			return
		}
		w.b.WriteString("\n## " + title + "\n\n")
		for _, p := range items {
			w.b.WriteString("- " + w.at(p.At) + opts.Escape(p.Text))
			if p.Who != "" {
				w.b.WriteString(opts.Labels.Who(p.Who))
			}
			w.end(p.Photo, p.Artifact)
		}
	}
	section(opts.Labels.Points, m.Points)
	section(opts.Labels.Decisions, m.Decisions)
	w.tail(m, true)
	return strings.TrimRight(w.b.String(), "\n")
}

// RenderOverview renders minutes.md of minutes with an overview: the headline,
// the core conclusions, any disagreements, then each group's topics, each
// decision after "Decided:", then the action items and open questions as
// without one, any referenced materials, and the AI note last. A literal * is
// escaped by the host's star escape, and the bold places are wrapped in ** by
// CardMarkdown. It is a verbatim move of writers.renderOverviewWith.
func RenderOverview(m *Minutes, opts RenderOptions) string {
	o := m.Overview
	w := newMD(m, opts)
	b := &w.b
	lb := opts.Labels
	w.head(m)
	if o.Headline != "" {
		b.WriteString("\n" + opts.Escape(o.Headline) + "\n")
	}
	if len(o.Conclusions) > 0 {
		b.WriteString("\n## " + lb.Conclusions + "\n\n")
		for _, c := range o.Conclusions {
			b.WriteString("- " + w.at(c.At) + CardMarkdown(c.Text, c.Strong))
			w.end(c.Photo, c.Artifact)
		}
	}
	w.debates(m.Debates)
	topic := "\n## "
	for _, g := range o.Groups {
		if len(o.Groups) > 1 {
			b.WriteString("\n## " + opts.Escape(g.Title) + "\n")
			topic = "\n### "
		}
		for _, t := range g.Topics {
			b.WriteString(topic + opts.Escape(t.Title) + "\n\n")
			for _, x := range t.Bullets {
				b.WriteString("- " + w.at(x.At))
				if x.Decision {
					b.WriteString(lb.Decided)
				}
				b.WriteString(CardMarkdown(x.Text, x.Strong))
				if x.Who != "" {
					b.WriteString(lb.Who(opts.Escape(x.Who)))
				}
				w.end(x.Photo, x.Artifact)
			}
		}
	}
	w.tail(m, false)
	b.WriteString("\n*" + lb.AINote + "*\n")
	return strings.TrimRight(b.String(), "\n")
}
