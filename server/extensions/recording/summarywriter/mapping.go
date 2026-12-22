package summarywriter

import (
	"time"

	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
)

// toMinutesDoc maps the pure built minutes onto the tagged minutes.json shape,
// carrying the version/revision/timestamps the orchestration assigns.
func toMinutesDoc(m *minutesalgo.Minutes, version, revision int64, generatedAt time.Time, lang string) *minutesDoc {
	d := &minutesDoc{
		Version: int(version), Revision: revision, GeneratedAt: generatedAt,
		Title: m.Title, When: m.When, Where: m.Where, Attendees: m.Attendees,
		Partial: m.Partial, MaterialsTruncated: m.MaterialsTruncated, Language: lang,
		Markdown: m.Markdown, Start: m.Start, End: m.End,
	}
	for _, p := range m.Points {
		d.Points = append(d.Points, minutePoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, p := range m.Decisions {
		d.Decisions = append(d.Decisions, minutePoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, a := range m.Actions {
		d.Actions = append(d.Actions, minuteAction{
			ID: string(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate,
			At: a.At, Photo: a.Photo, Artifact: a.Artifact,
		})
	}
	for _, o := range m.Open {
		d.Open = append(d.Open, minuteItem{Text: o.Text, At: o.At, Photo: o.Photo, Artifact: o.Artifact})
	}
	if m.Overview != nil {
		d.Overview = toOverviewDoc(m.Overview)
	}
	for _, db := range m.Debates {
		d.Debates = append(d.Debates, toDebateDoc(db))
	}
	for _, r := range m.References {
		d.References = append(d.References, minuteReference{
			N: r.N, Kind: string(r.Kind), Title: r.Title, URL: r.URL, Sharer: r.Sharer, At: r.At,
			Cited: r.Cited, HasImage: r.HasImage, UnreadableReason: r.UnreadableReason,
		})
	}
	return d
}

func toOverviewDoc(o *minutesalgo.Overview) *minuteOverview {
	d := &minuteOverview{Headline: o.Headline}
	for _, c := range o.Conclusions {
		d.Conclusions = append(d.Conclusions, minuteConclusion{
			Text: c.Text, Strong: c.Strong, At: c.At, Photo: c.Photo, Artifact: c.Artifact,
		})
	}
	for _, g := range o.Groups {
		gd := minuteGroup{Title: g.Title}
		for _, t := range g.Topics {
			td := minuteTopic{Title: t.Title, Icon: t.Icon}
			for _, b := range t.Bullets {
				td.Bullets = append(td.Bullets, minuteBullet{
					Text: b.Text, Strong: b.Strong, At: b.At, Photo: b.Photo, Artifact: b.Artifact,
					Who: b.Who, Decision: b.Decision,
				})
			}
			gd.Topics = append(gd.Topics, td)
		}
		d.Groups = append(d.Groups, gd)
	}
	return d
}

func toDebateDoc(db minutesalgo.StoredDebate) minuteDebate {
	d := minuteDebate{Question: db.Question, Topic: db.Topic, Status: string(db.Status), At: db.At}
	for _, p := range db.Positions {
		pd := minuteDebatePosition{
			Stance: p.Stance, At: p.At, Speaker: string(p.Speaker), SpeakerUnsure: p.SpeakerUnsure, Who: p.Who,
		}
		for _, a := range p.Also {
			pd.Also = append(pd.Also, minuteDebateAlso{
				At: a.At, Speaker: string(a.Speaker), SpeakerUnsure: a.SpeakerUnsure,
			})
		}
		d.Positions = append(d.Positions, pd)
	}
	if db.Outcome != nil {
		d.Outcome = &minuteDebateOutcome{Text: db.Outcome.Text, At: db.Outcome.At, Decision: db.Outcome.Decision}
	}
	return d
}

// toAlgoMinutes maps a stored minutesDoc back to the render algorithm shape
// (used by SetMinutesTodos and re-render paths).
func toAlgoMinutes(d *minutesDoc) *minutesalgo.Minutes {
	m := &minutesalgo.Minutes{
		Title: d.Title, When: d.When, Where: d.Where, Attendees: d.Attendees,
		Language: d.Language, Start: d.Start, End: d.End, Markdown: d.Markdown,
		Partial: d.Partial, MaterialsTruncated: d.MaterialsTruncated,
	}
	for _, p := range d.Points {
		m.Points = append(m.Points, minutesalgo.BuiltPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, p := range d.Decisions {
		m.Decisions = append(m.Decisions, minutesalgo.BuiltPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, a := range d.Actions {
		m.Actions = append(m.Actions, minutesalgo.BuiltAction{
			ID: minutesalgo.ActionID(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate,
			At: a.At, Photo: a.Photo, Artifact: a.Artifact,
		})
	}
	for _, o := range d.Open {
		m.Open = append(m.Open, minutesalgo.BuiltItem{Text: o.Text, At: o.At, Photo: o.Photo, Artifact: o.Artifact})
	}
	return m
}
