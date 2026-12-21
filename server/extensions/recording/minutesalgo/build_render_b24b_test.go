package minutesalgo

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// b24bClock is the test "[HH:MM:SS] " prefix, mirroring the host's clockAt.
func b24bClock(sec float64) string {
	return "[" + time.Unix(int64(sec), 0).UTC().Format("15:04:05") + "] "
}

func b24bLabels() RenderLabels {
	return RenderLabels{
		Points:             "Points",
		Decisions:          "Decisions",
		Actions:            "Actions",
		Open:               "Open",
		Conclusions:        "Conclusions",
		Decided:            "Decided: ",
		References:         "References",
		AINote:             "AI note",
		Partial:            "Partial",
		MaterialsTruncated: "Materials truncated",
		ListSep:            ", ",
		Who:                func(w string) string { return " (" + w + ")" },
		When:               func(w string) string { return "When: " + w },
		Where:              func(w string) string { return "Where: " + w },
		Attendees:          func(n string) string { return "Attendees: " + n },
		Owner:              func(w string) string { return "(" + w + ") " },
		By:                 func(b string) string { return " — " + b },
		Photo:              func(n int) string { return " [P" + strconv.Itoa(n) + "]" },
		Material:           func(n int) string { return " [M" + strconv.Itoa(n) + "]" },
		MaterialNamed:      func(n int, t string) string { return " [M" + strconv.Itoa(n) + "] " + t },
		MaterialUnreadable: func(r string) string { return "unreadable: " + r },
	}
}

func b24bOpts(esc func(string) string) RenderOptions {
	if esc == nil {
		esc = func(s string) string { return s }
	}
	return RenderOptions{
		Labels: b24bLabels(),
		Clock:  b24bClock,
		Escape: esc,
		Debate: DebateRenderOptions{
			Labels: DebateLabels{Heading: "Debates", StatusOpen: " (open)", StatusSettled: " (settled)", Outcome: "Outcome: "},
			Clock:  b24bClock,
			Esc:    esc,
		},
	}
}

func TestB24BNotesForMerge(t *testing.T) {
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	chunk := []Line{{N: 5, At: 40}, {N: 6, At: 50, Speaker: "s2", Unsure: true}, {Photo: 2, At: 55}, {N: 7, At: 60}, {N: 8, At: 70, Persona: true}}
	a := Answer{
		Where:     "**Room 3**",
		Attendees: []string{"**Bo**"},
		Topics: []Topic{
			{Title: "Late", Points: []Point{{Text: "late **one**", Citation: Citation{Line: 8}}}},
			{Title: "**Early**", Points: []Point{{Text: "early", Citation: Citation{Line: 5}}}, Decisions: []Item{{Text: "board", Citation: Citation{Photo: 2}}}},
		},
		Points:    []Point{{Text: "outside", Citation: Citation{Line: 7}}},
		Open:      []Item{{Text: "open **q**", Citation: Citation{Line: 8}}},
		Actions:   []Action{{What: "**send** it", Who: "**Bo**", By: "**Friday**", DueDate: "**2026-11-13**", Citation: Citation{Line: 6}}},
		Decisions: nil,
	}
	p := NotesForMerge(2, a, chunk, start, time.UTC, 10)
	if p.Part != 2 || p.From != "14:00:40" || p.To != "14:01:10" {
		t.Fatalf("part window %+v", p)
	}
	if p.Where != "Room 3" || len(p.Attendees) != 1 || p.Attendees[0] != "Bo" {
		t.Fatalf("where/attendees %q %v", p.Where, p.Attendees)
	}
	got := func(list []MergeNote) string {
		var out []string
		for _, n := range list {
			out = append(out, n.Text+"〈"+n.Topic+"〉")
		}
		return strings.Join(out, " | ")
	}
	if want := "early〈Early〉 | outside〈〉 | late one〈Late〉"; got(p.Points) != want {
		t.Errorf("points %q want %q", got(p.Points), want)
	}
	if len(p.Decisions) != 1 || p.Decisions[0].Photo != 2 || p.Decisions[0].Text != "board" {
		t.Errorf("decisions %+v", p.Decisions)
	}
	if len(p.Actions) != 1 || p.Actions[0].Who != "Bo" || p.Actions[0].By != "Friday" || p.Actions[0].DueDate != "2026-11-13" || p.Actions[0].Text != "send it" {
		t.Errorf("actions %+v", p.Actions)
	}
	// Speaker formatting: unsure s2 -> S2?, Persona line -> Persona.
	var speakerForLine6, speakerForLine8 string
	for _, n := range p.Actions {
		if n.Line == 6 {
			speakerForLine6 = n.Speaker
		}
	}
	for _, n := range p.Points {
		if n.Line == 8 {
			speakerForLine8 = n.Speaker
		}
	}
	if speakerForLine6 != "S2?" {
		t.Errorf("line6 speaker %q want S2?", speakerForLine6)
	}
	if speakerForLine8 != "Persona" {
		t.Errorf("line8 speaker %q want Persona", speakerForLine8)
	}
}

func TestB24BBuildMinutesUnusableAndDedup(t *testing.T) {
	read := []Line{{N: 1, At: 0, Text: "we ship Friday"}, {N: 2, At: 10, Text: "张三 writes tests"}}
	in := BuildInput{
		Answer: Answer{Points: []Point{{Text: "orphan", Citation: Citation{Line: 99}}}},
		Read:   read,
		Zone:   time.UTC, Language: "en", Day: "2026-11-10",
	}
	if _, _, err := BuildMinutes(in); !errors.Is(err, ErrMinutesUnusable) {
		t.Fatalf("zero citation err = %v, want ErrMinutesUnusable", err)
	}

	in.Answer = Answer{
		Attendees: []string{"Ann", "ann"},
		Decisions: []Item{
			{Text: "Ship Friday", Citation: Citation{Line: 99}},
			{Text: "Ship Friday", Citation: Citation{Line: 1}},
		},
		Actions: []Action{
			{Who: "Ann", What: "plan", By: "Thu", DueDate: "2026-11-12", Citation: Citation{Line: 1}},
			{What: "old", By: "last year", DueDate: "2025-11-12", Citation: Citation{Line: 1}},
		},
	}
	in.CalendarAttendees = []string{"Ada"}
	m, why, err := BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Decisions) != 1 || m.Decisions[0].At != 0 {
		t.Errorf("decisions %+v", m.Decisions)
	}
	if len(m.Actions) != 2 {
		t.Fatalf("actions %+v", m.Actions)
	}
	if m.Actions[0].ID != "a1" || m.Actions[1].ID != "a2" {
		t.Errorf("action ids %q %q", m.Actions[0].ID, m.Actions[1].ID)
	}
	if m.Actions[0].DueDate != "2026-11-12" || m.Actions[1].DueDate != "" {
		t.Errorf("due dates %q %q", m.Actions[0].DueDate, m.Actions[1].DueDate)
	}
	if why == "" {
		t.Error("expected a no-overview reason for non-topic items")
	}
}

func TestB24BBuildMinutesOverviewAndDebates(t *testing.T) {
	read := []Line{
		{N: 1, At: 10, Text: "Ada says keep cap"},
		{N: 2, At: 20, Text: "Bo says raise cap"},
		{N: 6, At: 60, Text: "Decided keep limit"},
	}
	in := BuildInput{
		Answer: Answer{
			Topics: []Topic{{Title: "Export", Points: []Point{{Text: "Discussed", Citation: Citation{Line: 1}}},
				Decisions: []Item{{Text: "Keep limit", Citation: Citation{Line: 6}}}}},
			Debates: []Debate{{Question: "Cap?", Status: DebateOpen, Positions: []DebatePosition{
				{Stance: "Keep", Line: 1, Who: "Ada"}, {Stance: "Raise", Line: 2, Who: "Bo"}}}},
		},
		Read: read, Zone: time.UTC, Language: "en", Day: "2026-11-10",
		People: []string{"Ada", "Bo"}, Joined: true, Numbered: true, StoreSpan: true,
	}
	m, why, err := BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if why != "" {
		t.Errorf("overview why = %q, want empty", why)
	}
	if m.Overview == nil || len(m.Overview.Groups) != 1 || len(m.Overview.Groups[0].Topics) != 1 {
		t.Fatalf("overview %+v", m.Overview)
	}
	if len(m.Debates) != 1 || m.Debates[0].Status != DebateOpen || len(m.Debates[0].Positions) != 2 {
		t.Fatalf("debates %+v", m.Debates)
	}
	if m.Debates[0].Positions[0].Span == nil || m.Debates[0].Positions[0].Span[1] < m.Debates[0].Positions[0].Span[0] {
		t.Errorf("store span missing %+v", m.Debates[0].Positions[0])
	}
}

func TestB24BBuildReferences(t *testing.T) {
	refs := BuildReferences([]ReferenceSource{
		{N: 1, Kind: ArtifactDoc, Title: "Spec", URL: "https://e/spec", At: 5},
		{N: 2, Kind: ArtifactLink, URL: "https://e/link", Sharer: "Ada"},
	}, map[int]bool{1: true})
	if len(refs) != 2 {
		t.Fatalf("refs %+v", refs)
	}
	if refs[0].Title != "Spec" || !refs[0].Cited || refs[0].Kind != ArtifactDoc {
		t.Errorf("ref0 %+v", refs[0])
	}
	if refs[1].Title != "https://e/link" || refs[1].Cited {
		t.Errorf("ref1 %+v", refs[1])
	}
	if BuildReferences(nil, nil) != nil {
		t.Error("empty artifacts must yield nil")
	}
}

func TestB24BRenderMinutesLegacy(t *testing.T) {
	m := &Minutes{
		Title: "Weekly", When: "2026-11-10 14:00–15:00", Where: "Room 3",
		Attendees:  []string{"Ada", "Bo"},
		Points:     []BuiltPoint{{Text: "Ship Friday", At: 0, Who: "Ada"}},
		Decisions:  []BuiltPoint{{Text: "Keep cap", At: 10, Artifact: 1}, {Text: "Ship", At: 15, Who: "Bo"}},
		Actions:    []BuiltAction{{ID: "a1", Who: "Bo", What: "Write tests", At: 20, By: "Friday"}},
		Open:       []BuiltItem{{Text: "What next", At: 30, Photo: 1}},
		References: []MinutesReference{{N: 1, Kind: ArtifactDoc, Title: "Spec [v2]", URL: "https://e/s?a=1&b=2"}},
		Partial:    true, MaterialsTruncated: true,
	}
	got := RenderMinutes(m, b24bOpts(nil))
	for _, want := range []string{
		"# Weekly", "When: 2026-11-10 14:00–15:00", "Where: Room 3", "Attendees: Ada, Bo",
		"## Points", "- [00:00:00] Ship Friday (Ada)",
		"## Decisions", "Keep cap [M1]", "- [00:00:15] Ship (Bo)",
		"## Actions", "(Bo) Write tests — Friday",
		"## Open", "What next [P1]",
		"## References", "[M1] [Spec \\[v2\\]](https://e/s?a=1&b=2)",
		"> Partial", "> Materials truncated",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("legacy markdown missing %q\n---\n%s", want, got)
		}
	}
}

func TestB24BRenderOverviewEscapeAndEmpty(t *testing.T) {
	m := &Minutes{
		Title: "T *x*", When: "w",
		Overview: &Overview{
			Headline:    "Head *line*",
			Conclusions: []CardConclusion{{Text: "Conc", Strong: []string{"c"}, At: 0}},
			Groups: []CardGroup{{Title: "", Topics: []CardTopic{{Title: "Topic *t*", Bullets: []CardBullet{
				{Text: "Bullet", At: 1, Decision: true, Who: "Ada"},
			}}}}},
		},
		Actions: []BuiltAction{{What: "Do *it*", At: 2}},
	}
	opts := b24bOpts(EscapeStars)
	got := RenderOverview(m, opts)
	for _, want := range []string{
		"# T \\*x\\*", "Head \\*line\\*", "## Conclusions",
		"## Topic \\*t\\*", "Decided: ", "Bullet", "(Ada)",
		"Do \\*it\\*", "*AI note*",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("overview missing %q\n---\n%s", want, got)
		}
	}
	// Multiple groups use ## for the group and ### for the topic.
	m.Overview.Groups = append(m.Overview.Groups, CardGroup{Title: "G2", Topics: []CardTopic{{Title: "T2", Bullets: []CardBullet{{Text: "B2"}}}}})
	got2 := RenderOverview(m, opts)
	if !strings.Contains(got2, "\n## G2\n") || !strings.Contains(got2, "\n### T2\n") {
		t.Errorf("group/topic heading levels wrong:\n%s", got2)
	}
}

func TestB24BEscapeMarkdownLinkText(t *testing.T) {
	if got := EscapeMarkdownLinkText("a[b]c"); got != `a\[b\]c` {
		t.Fatalf("escape = %q", got)
	}
}
