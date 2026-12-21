package captures

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/capturetext"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The briefing's quick-capture lines (#13502, docs/assistant/health.md "Quick capture"): how many captures wait to be
// sorted, then those filed since the window began, each by its title and track, at most captureBriefRows of them.
// Sensitive ones (a category, or not tagged) are only counted: "1 capture". None of it names a sensitive capture's
// content, track or title. This is part of the Core read plane and keeps working with the write module built out.

// captureBriefRows is the most filed captures a briefing names.
const captureBriefRows = 5

// BriefLines are the briefing's quick-capture lines in l, for a run whose window began at since; none when there is
// nothing to say (or no store keeps captures).
func (c *Component) BriefLines(ctx context.Context, l i18n.Lang, since time.Time) []string {
	st, ok := c.host.Store().(captureswire.Reader)
	if !ok {
		return nil
	}
	waiting, err := st.Captures(ctx, captureswire.Filter{Statuses: []assistantwire.CaptureStatus{
		assistantwire.CaptureNew, assistantwire.CaptureSorted, assistantwire.CaptureFailed}, Limit: captureListMax})
	if err != nil {
		c.host.Logf("captures: briefing: %v", err)
		return nil
	}
	filed, err := st.Captures(ctx, captureswire.Filter{Statuses: []assistantwire.CaptureStatus{assistantwire.CaptureFiled},
		UpdatedSince: since, Limit: captureListMax})
	if err != nil {
		c.host.Logf("captures: briefing: %v", err)
		return nil
	}
	var lines []string
	if len(waiting) > 0 {
		lines = append(lines, i18n.T(l, "assistant-captures.waiting", i18n.Args{"count": len(waiting)}))
	}
	cats := c.captureCategories(ctx, filed)
	sensitive, shown, more := 0, 0, 0
	for _, row := range filed {
		cc := cats[string(row.ID)]
		if cc.Sensitive() {
			sensitive++
			continue
		}
		if shown >= captureBriefRows {
			more++
			continue
		}
		shown++
		var sorted assistantwire.CaptureSort
		_ = json.Unmarshal(row.Sort, &sorted)
		var to assistantwire.CaptureFiledTo
		_ = json.Unmarshal(row.FiledTo, &to)
		slug, title := to.Track, ""
		if e, ok := c.host.Track(ctx, to.Track); ok {
			slug, title = e.Slug(), e.Title()
		}
		lines = append(lines, capturetext.Line(l, row, sorted, slug, title, cc))
	}
	if more > 0 {
		lines = append(lines, i18n.T(l, "assistant-captures.more", i18n.Args{"count": more}))
	}
	if sensitive > 0 {
		lines = append(lines, i18n.T(l, "assistant-captures.count", i18n.Args{"count": sensitive}))
	}
	return lines
}
