package minutesalgo

import (
	"cmp"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ErrMinutesUnusable is the sentinel BuildMinutes returns when the model
// answer cites none of the lines read (a transcript line, photo or artifact).
// The writers bridge it to their own errMinutesUnusable so errors.Is and the
// stored failure text stay unchanged.
var ErrMinutesUnusable = errors.New("no item of the answer cites a transcript line")

// placedPoint is a point or decision BuildMinutes kept with the answer topic it came from
// (-1: outside topics), its bold places and the transcript line it cited (0
// when it cited a photo).
type placedPoint struct {
	item   BuiltPoint
	topic  int
	strong []string
	line   int
}

// BuildMinutes checks the model's answer against the lines it read: every item
// must cite one of them (a transcript line, or a photo: its time then), a
// person must be named in them or in the calendar, a due date must be a real
// day from the meeting on (within a year). A photo's words count as said. It
// returns the built minutes and, when the summary card is absent, the reason
// why (the host logs it). A zero-citation answer returns ErrMinutesUnusable.
// It is a verbatim move of writers.buildMinutesWith; all host facts arrive in
// in so the package stays free of server/internal, i18n and IO.
func BuildMinutes(in BuildInput) (*Minutes, string, error) {
	a := in.Answer
	read := in.Read
	at, photoSec, artifactSec := map[int]float64{}, map[int]float64{}, map[int]float64{}
	lineByN := map[int]Line{}
	hasPersona := false
	var saidB strings.Builder
	for _, l := range read {
		switch {
		case l.Photo > 0:
			photoSec[l.Photo] = l.At
		case l.Artifact > 0:
			artifactSec[l.Artifact] = l.At
		default:
			at[l.N] = l.At
			lineByN[l.N] = l
			if l.Persona {
				hasPersona = true
			}
		}
		saidB.WriteString(l.Text)
		saidB.WriteByte('\n')
	}
	raw := saidB.String()
	said := strings.ToLower(raw)
	// Who is named: the people who joined (else the calendar's), or anyone the
	// calendar lists or the transcript says.
	calendar := slices.Clone(in.People)
	for _, c := range in.CalendarAttendees {
		if !slices.Contains(calendar, c) {
			calendar = append(calendar, c)
		}
	}
	named := func(who string) string {
		who = PlainLine(who)
		if who == "" {
			return ""
		}
		if hasPersona && strings.EqualFold(who, "Persona") {
			return "Persona"
		}
		for _, c := range calendar {
			if strings.EqualFold(c, who) {
				return c
			}
		}
		if Spoken(raw, who) {
			return who
		}
		return ""
	}
	cited := 0
	// Photo, line, and/or artifact: an item may cite a transcript line together
	// with a shared artifact, or a shared artifact directly. One citing nothing
	// read is dropped.
	line := func(l, p, art int) (float64, int, int, bool) {
		artN := 0
		artAt, artOK := artifactSec[art]
		if artOK && art > 0 {
			artN = art
		}
		if sec, ok := photoSec[p]; ok && p > 0 {
			cited++
			return sec, p, artN, true
		}
		if sec, ok := at[l]; ok {
			cited++
			return sec, 0, artN, true
		}
		if artN > 0 {
			cited++
			return artAt, 0, artN, true
		}
		return 0, 0, 0, false
	}
	m := &Minutes{Title: cmp.Or(in.RecordingTitle, in.CalendarTitle, PlainLine(a.Title), in.UntitledTitle),
		When: in.When, Language: in.Language, ModelTitle: in.ModelTitle}
	m.Start, m.End = in.Start, in.End
	if in.CalendarLocation != "" {
		m.Where = in.CalendarLocation
	} else if w := PlainLine(a.Where); w != "" && strings.Contains(said, strings.ToLower(w)) {
		m.Where = w
	}
	// The attendees: the people who joined when the meeting platform named
	// them, and nobody else; otherwise the calendar's and those the model heard
	// named.
	m.Attendees = append(m.Attendees, in.People...)
	for _, p := range a.Attendees {
		if in.Joined {
			break
		}
		if n := named(p); n != "" && !slices.Contains(m.Attendees, n) {
			if hasPersona && strings.EqualFold(n, "Persona") {
				continue
			}
			m.Attendees = append(m.Attendees, n)
		}
	}
	seen := map[string]bool{}
	fresh := func(section, text string) bool {
		k := section + "\x00" + text
		if text == "" || seen[k] {
			return false
		}
		seen[k] = true
		return true
	}
	// The citation first: an item citing nothing read must not hide a later copy
	// of it that does. The points and decisions of the topics first, then those
	// outside them (the old shape); each without its ** marks, which become its
	// bold places (StrongText). topic is the answer's topic it came in, -1
	// outside topics.
	var points []placedPoint
	var decisions []placedPoint
	point := func(x Point, topic int) {
		if t, strong := StrongText(x.Text, MinutesTextRunes); t != "" {
			if sec, photo, artifact, ok := line(x.Line, x.Photo, x.Artifact); ok && fresh("p", t) {
				lineN := 0
				if photo == 0 && at[x.Line] == sec && x.Line > 0 {
					lineN = x.Line
				}
				who := named(x.Who)
				if who == "" && lineN > 0 && lineByN[lineN].Persona {
					who = "Persona"
				}
				points = append(points, placedPoint{BuiltPoint{Text: t, At: sec, Photo: photo, Artifact: artifact, Who: who}, topic, strong, lineN})
			}
		}
	}
	decision := func(x Item, topic int) {
		if t, strong := StrongText(x.Text, MinutesTextRunes); t != "" {
			if sec, photo, artifact, ok := line(x.Line, x.Photo, x.Artifact); ok && fresh("d", t) {
				lineN := 0
				if photo == 0 && at[x.Line] == sec && x.Line > 0 {
					lineN = x.Line
				}
				decisions = append(decisions, placedPoint{BuiltPoint{Text: t, At: sec, Photo: photo, Artifact: artifact}, topic, strong, lineN})
			}
		}
	}
	for i, t := range a.Topics {
		for _, x := range t.Points {
			point(x, i)
		}
		for _, x := range t.Decisions {
			decision(x, i)
		}
	}
	for _, x := range a.Points {
		point(x, -1)
	}
	for _, x := range a.Decisions {
		decision(x, -1)
	}
	for _, x := range a.Actions {
		if t := CardLine(x.What, MinutesTextRunes); t != "" {
			// The same task for two people is two actions.
			if sec, photo, artifact, ok := line(x.Line, x.Photo, x.Artifact); ok && fresh("a"+PlainLine(x.Who), t) {
				by := PlainLine(x.By)
				due := ""
				if by != "" { // a date only for a deadline someone said
					due = DueDate(StripMarks(x.DueDate), in.Day)
				}
				m.Actions = append(m.Actions, BuiltAction{Who: named(x.Who), What: t, By: by, DueDate: due, At: sec, Photo: photo, Artifact: artifact})
			}
		}
	}
	for _, x := range a.Open {
		if t := CardLine(x.Text, MinutesTextRunes); t != "" {
			if sec, photo, artifact, ok := line(x.Line, x.Photo, x.Artifact); ok && fresh("o", t) {
				m.Open = append(m.Open, BuiltItem{Text: t, At: sec, Photo: photo, Artifact: artifact})
			}
		}
	}
	// Nothing that cites the transcript (an empty or unrelated answer) is not
	// minutes. The conclusions never count.
	if cited == 0 {
		return nil, "", ErrMinutesUnusable
	}
	slices.SortStableFunc(points, func(x, y placedPoint) int { return cmp.Compare(x.item.At, y.item.At) })
	slices.SortStableFunc(decisions, func(x, y placedPoint) int { return cmp.Compare(x.item.At, y.item.At) })
	sort.SliceStable(m.Actions, func(i, j int) bool { return m.Actions[i].At < m.Actions[j].At })
	sort.SliceStable(m.Open, func(i, j int) bool { return m.Open[i].At < m.Open[j].At })
	points, decisions = capPlacedPoints(points), capPlacedPoints(decisions)
	m.Actions, m.Open = capBuiltActions(m.Actions), capBuiltItems(m.Open)
	m.Points = builtPoints(points)
	m.Decisions = builtPoints(decisions)
	for i := range m.Actions {
		m.Actions[i].ID = ActionID("a" + strconv.Itoa(i+1))
	}
	// The summary card, when every point and decision kept is under a titled
	// topic (BuildOverview); otherwise the minutes are as before, and the host
	// logs the reason.
	pp := make([]PlacedPoint, len(points))
	for i, p := range points {
		pp[i] = PlacedPoint{Text: p.item.Text, At: p.item.At, Photo: p.item.Photo, Artifact: p.item.Artifact, Who: p.item.Who,
			Topic: p.topic, Strong: p.strong}
	}
	dd := make([]PlacedItem, len(decisions))
	for i, d := range decisions {
		dd[i] = PlacedItem{Text: d.item.Text, At: d.item.At, Photo: d.item.Photo, Artifact: d.item.Artifact,
			Topic: d.topic, Strong: d.strong}
	}
	var why string
	m.Overview, why = BuildOverview(a, pp, dd, at, photoSec, artifactSec, m.Title)
	decisionLines := make([]int, len(decisions))
	for i, d := range decisions {
		decisionLines[i] = d.line
	}
	m.Debates = BuildDebates(a.Debates, lineByN, decisionLines, named, in.StoreSpan, in.Numbered)
	return m, why, nil
}

// MinutesTextRunes is the per-item text cap (writers minutesTextRunes).
const MinutesTextRunes = 400

func capPlacedPoints(s []placedPoint) []placedPoint { return SpreadN(s, MaxItems) }
func capBuiltActions(s []BuiltAction) []BuiltAction { return SpreadN(s, MaxItems) }
func capBuiltItems(s []BuiltItem) []BuiltItem       { return SpreadN(s, MaxItems) }

func builtPoints(list []placedPoint) []BuiltPoint {
	var out []BuiltPoint
	for _, p := range list {
		out = append(out, p.item)
	}
	return out
}

// BuildReferences lists the shared materials of artifacts in their stored
// order, marking each Cited when its number is in cited. It is a verbatim move
// of writers.buildMinutesReferences.
func BuildReferences(artifacts []ReferenceSource, cited map[int]bool) []MinutesReference {
	if len(artifacts) == 0 {
		return nil
	}
	out := make([]MinutesReference, 0, len(artifacts))
	for _, a := range artifacts {
		out = append(out, MinutesReference{
			N:                a.N,
			Kind:             a.Kind,
			Title:            cmp.Or(a.Title, a.URL),
			URL:              a.URL,
			Sharer:           a.Sharer,
			At:               a.At,
			Cited:            cited[a.N],
			HasImage:         a.HasImage,
			UnreadableReason: a.UnreadableReason,
		})
	}
	return out
}
