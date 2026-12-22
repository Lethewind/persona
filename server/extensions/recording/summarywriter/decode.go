package summarywriter

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	recapalgo "github.com/nwverse/persona/server/extensions/recording/recapalgo"
)

// modelNumber parses a citation number the model wrote as 12, "12", "[12]" or
// "L12"; anything else is 0. cut lists the wrapper characters to trim.
func modelNumber(data json.RawMessage, cut string) int {
	data = bytes.TrimSpace(data)
	text := string(data)
	if len(data) > 0 && data[0] == '"' {
		var s string
		if json.Unmarshal(data, &s) != nil {
			return 0
		}
		text = s
	}
	text = strings.Trim(strings.TrimSpace(text), cut)
	if f, err := strconv.ParseFloat(text, 64); err == nil && f == float64(int(f)) && f > 0 {
		return int(f)
	}
	return 0
}

// lenientString decodes a string the model wrote; a non-string becomes "".
func lenientString(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// lenientObjectList decodes a JSON array of objects leniently: a non-array
// becomes nil, and elements that are not objects or fail to decode are skipped.
func lenientObjectList[T any](raw json.RawMessage) []T {
	var items []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []T
	for _, item := range items {
		b := bytes.TrimSpace(item)
		if len(b) == 0 || b[0] != '{' {
			continue
		}
		var x T
		if json.Unmarshal(b, &x) == nil {
			out = append(out, x)
		}
	}
	return out
}

// --- minutes answer ---

type answerConclusion struct {
	Text     json.RawMessage `json:"text"`
	Line     json.RawMessage `json:"line"`
	Photo    json.RawMessage `json:"photo"`
	Artifact json.RawMessage `json:"artifact"`
}

func (c answerConclusion) citation() minutesalgo.Citation {
	return minutesalgo.Citation{
		Line: modelNumber(c.Line, "[]#Ll "), Photo: modelNumber(c.Photo, "[]#Pp "),
		Artifact: modelNumber(c.Artifact, "[]#MmAa "),
	}
}

type answerPoint struct {
	Text     string          `json:"text"`
	Line     json.RawMessage `json:"line"`
	Photo    json.RawMessage `json:"photo"`
	Artifact json.RawMessage `json:"artifact"`
	Who      string          `json:"who"`
}

func (p answerPoint) citation() minutesalgo.Citation {
	return minutesalgo.Citation{
		Line: modelNumber(p.Line, "[]#Ll "), Photo: modelNumber(p.Photo, "[]#Pp "),
		Artifact: modelNumber(p.Artifact, "[]#MmAa "),
	}
}

type answerItem struct {
	Text     string          `json:"text"`
	Line     json.RawMessage `json:"line"`
	Photo    json.RawMessage `json:"photo"`
	Artifact json.RawMessage `json:"artifact"`
}

func (i answerItem) citation() minutesalgo.Citation {
	return minutesalgo.Citation{
		Line: modelNumber(i.Line, "[]#Ll "), Photo: modelNumber(i.Photo, "[]#Pp "),
		Artifact: modelNumber(i.Artifact, "[]#MmAa "),
	}
}

type answerAction struct {
	Who      string          `json:"who"`
	What     string          `json:"what"`
	By       string          `json:"by"`
	DueDate  string          `json:"due_date"`
	Line     json.RawMessage `json:"line"`
	Photo    json.RawMessage `json:"photo"`
	Artifact json.RawMessage `json:"artifact"`
}

func (a answerAction) citation() minutesalgo.Citation {
	return minutesalgo.Citation{
		Line: modelNumber(a.Line, "[]#Ll "), Photo: modelNumber(a.Photo, "[]#Pp "),
		Artifact: modelNumber(a.Artifact, "[]#MmAa "),
	}
}

type answerAlso struct {
	Line   json.RawMessage `json:"line"`
	Holder json.RawMessage `json:"holder"`
}

type answerPosition struct {
	Stance json.RawMessage `json:"stance"`
	Line   json.RawMessage `json:"line"`
	Who    json.RawMessage `json:"who"`
	Holder json.RawMessage `json:"holder"`
	Also   json.RawMessage `json:"also"`
}

type answerOutcome struct {
	Text json.RawMessage `json:"text"`
	Line json.RawMessage `json:"line"`
}

type answerDebate struct {
	Question  json.RawMessage `json:"question"`
	Topic     json.RawMessage `json:"topic"`
	Status    json.RawMessage `json:"status"`
	Positions json.RawMessage `json:"positions"`
	Outcome   json.RawMessage `json:"outcome"`
}

type minutesAnswer struct {
	Title       string          `json:"title"`
	Where       string          `json:"where"`
	Attendees   []string        `json:"attendees"`
	Headline    json.RawMessage `json:"headline"`
	Conclusions json.RawMessage `json:"conclusions"`
	Topics      json.RawMessage `json:"topics"`
	Points      []answerPoint   `json:"points"`
	Decisions   []answerItem    `json:"decisions"`
	Actions     []answerAction  `json:"actions"`
	Open        []answerItem    `json:"open"`
	Debates     json.RawMessage `json:"debates"`
}

// decodeMinutesAnswer parses the model JSON leniently. It returns the strong
// algorithm Answer the pure build consumes.
func decodeMinutesAnswer(raw []byte) (minutesalgo.Answer, error) {
	var a minutesAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return minutesalgo.Answer{}, err
	}
	out := minutesalgo.Answer{
		Title:     a.Title,
		Where:     a.Where,
		Attendees: a.Attendees,
		Headline:  lenientString(a.Headline),
	}
	for _, c := range lenientObjectList[answerConclusion](a.Conclusions) {
		out.Conclusions = append(out.Conclusions, minutesalgo.Conclusion{
			Text: lenientString(c.Text), Citation: c.citation(),
		})
	}
	// Topics are lenient-decoded member by member.
	if len(a.Topics) > 0 {
		var rawTopics []json.RawMessage
		if json.Unmarshal(a.Topics, &rawTopics) == nil {
			for _, rt := range rawTopics {
				var t struct {
					Title     json.RawMessage `json:"title"`
					Group     json.RawMessage `json:"group"`
					Icon      json.RawMessage `json:"icon"`
					Points    []answerPoint   `json:"points"`
					Decisions []answerItem    `json:"decisions"`
				}
				if json.Unmarshal(rt, &t) != nil {
					continue
				}
				topic := minutesalgo.Topic{
					Title: lenientString(t.Title),
					Group: lenientString(t.Group),
					Icon:  lenientString(t.Icon),
				}
				for _, p := range t.Points {
					topic.Points = append(topic.Points, minutesalgo.Point{Text: p.Text, Who: p.Who, Citation: p.citation()})
				}
				for _, d := range t.Decisions {
					topic.Decisions = append(topic.Decisions, minutesalgo.Item{Text: d.Text, Citation: d.citation()})
				}
				out.Topics = append(out.Topics, topic)
			}
		}
	}
	for _, p := range a.Points {
		out.Points = append(out.Points, minutesalgo.Point{Text: p.Text, Who: p.Who, Citation: p.citation()})
	}
	for _, d := range a.Decisions {
		out.Decisions = append(out.Decisions, minutesalgo.Item{Text: d.Text, Citation: d.citation()})
	}
	for _, ac := range a.Actions {
		out.Actions = append(out.Actions, minutesalgo.Action{
			Who: ac.Who, What: ac.What, By: ac.By, DueDate: ac.DueDate, Citation: ac.citation(),
		})
	}
	for _, o := range a.Open {
		out.Open = append(out.Open, minutesalgo.Item{Text: o.Text, Citation: o.citation()})
	}
	for _, d := range lenientObjectList[answerDebate](a.Debates) {
		dd := minutesalgo.Debate{
			Question: lenientString(d.Question),
			Topic:    lenientString(d.Topic),
			Status:   minutesalgo.DebateStatus(lenientString(d.Status)),
		}
		if dd.Status != minutesalgo.DebateOpen && dd.Status != minutesalgo.DebateSettled {
			dd.Status = minutesalgo.DebateOpen
		}
		for _, p := range lenientObjectList[answerPosition](d.Positions) {
			dp := minutesalgo.DebatePosition{
				Stance: lenientString(p.Stance),
				Line:   modelNumber(p.Line, "[]#Ll "),
				Who:    lenientString(p.Who),
				Holder: lenientString(p.Holder),
			}
			for _, al := range lenientObjectList[answerAlso](p.Also) {
				dp.Also = append(dp.Also, minutesalgo.DebateAlso{
					Line:   modelNumber(al.Line, "[]#Ll "),
					Holder: lenientString(al.Holder),
				})
			}
			dd.Positions = append(dd.Positions, dp)
		}
		if ob := bytes.TrimSpace(d.Outcome); len(ob) > 0 && ob[0] == '{' {
			var oc answerOutcome
			if json.Unmarshal(ob, &oc) == nil {
				dd.Outcome = &minutesalgo.DebateOutcome{Text: lenientString(oc.Text), Line: modelNumber(oc.Line, "[]#Ll ")}
			}
		}
		out.Debates = append(out.Debates, dd)
	}
	return out, nil
}

// --- recap answer ---

type recapAnswerPoint struct {
	Text string          `json:"text"`
	Line json.RawMessage `json:"line"`
	Who  string          `json:"who"`
}

type recapAnswerEntry struct {
	FromLine json.RawMessage    `json:"from_line"`
	ToLine   json.RawMessage    `json:"to_line"`
	Kind     string             `json:"kind"`
	Title    string             `json:"title"`
	Meeting  json.RawMessage    `json:"meeting"`
	Points   []recapAnswerPoint `json:"points"`
}

type recapAnswerAction struct {
	Who     string          `json:"who"`
	What    string          `json:"what"`
	By      string          `json:"by"`
	DueDate string          `json:"due_date"`
	Line    json.RawMessage `json:"line"`
}

type dayAnswer struct {
	Summary  string              `json:"summary"`
	Entries  []recapAnswerEntry  `json:"entries"`
	Timeline []recapAnswerEntry  `json:"timeline"`
	Actions  []recapAnswerAction `json:"actions"`
}

func decodeRecapAnswer(raw []byte) (recapalgo.Answer, error) {
	var a dayAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return recapalgo.Answer{}, err
	}
	out := recapalgo.Answer{Summary: a.Summary}
	entries := a.Timeline
	if len(entries) == 0 {
		entries = a.Entries
	}
	for _, e := range entries {
		en := recapalgo.AnswerEntry{
			FromLine: modelNumber(e.FromLine, "[]#Ll "), ToLine: modelNumber(e.ToLine, "[]#Ll "),
			Kind: recapalgo.EntryKind(e.Kind), Title: e.Title, Meeting: modelNumber(e.Meeting, "[]#Ll "),
		}
		for _, p := range e.Points {
			en.Points = append(en.Points, recapalgo.AnswerPoint{
				Text: p.Text, Line: modelNumber(p.Line, "[]#Ll "), Who: p.Who,
			})
		}
		out.Timeline = append(out.Timeline, en)
	}
	for _, ac := range a.Actions {
		out.Actions = append(out.Actions, recapalgo.AnswerAction{
			Who: ac.Who, What: ac.What, By: ac.By, DueDate: ac.DueDate,
			Line: modelNumber(ac.Line, "[]#Ll "),
		})
	}
	return out, nil
}
