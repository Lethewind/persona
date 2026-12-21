//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ai "github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers/writerstest"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	minutesTokens      = 6000
	minutesMergeTokens = 8000
)

// longMeeting is a synthetic meeting of about 75 minutes: 460 caption lines spread evenly over it (as a meeting
// platform's captions are: start == end, no speakers), a new topic every 5 minutes, and in its last section a decision
// with a figure and an owner, and an action. Long enough to be noted in two parts and merged.
func longMeeting(start time.Time) recordingwire.RecordingUpload {
	const lines, seconds = 460, 75 * 60
	topics := []string{"storage migration", "alert routing", "on-call rota", "cache rollout", "index rebuild",
		"build pipeline", "test flakiness", "dashboards", "quota review", "compaction", "release train", "docs refresh",
		"capacity plan", "load tests", "default index"}
	var segs []kbwire.RecordingSegment
	for i := range lines {
		at := float64(i) * seconds / lines
		topic := topics[min(int(at/300), len(topics)-1)]
		text := fmt.Sprintf("%s step %d ok.", topic, i%7+1)
		switch i {
		case 440:
			text = "Decision: the default index switches to the new format on Monday, p99 stays under 12 ms."
		case 450:
			text = "Cleo owns the capacity report end to end and sends it by Thursday."
		}
		segs = append(segs, kbwire.RecordingSegment{Start: at, End: at, Text: text})
	}
	ended := start.Add(seconds * time.Second)
	return recordingwire.RecordingUpload{Revision: 1, StartedAt: start, EndedAt: &ended, Duration: seconds, Language: "en",
		Device: recordingwire.DeviceLark, Title: "Weekly storage sync", Segments: segs, Complete: true,
		Kind: recordingwire.RecordingMeeting}
}

var noteLineRe = regexp.MustCompile(`(?m)^- \[(\d+)\](?:〈([^〉]*)〉)? (.*)$`)

// partReply is a part's answer to its input user: a topic for each topic its lines name, two points each, and for the
// lines that carry one the decision and the action. upTo cuts the answer at that line (0: all of it).
func partReply(user string, upTo int) string {
	type topic struct {
		Title     string           `json:"title"`
		Points    []map[string]any `json:"points"`
		Decisions []map[string]any `json:"decisions,omitempty"`
		lines     []int
	}
	var topics []*topic
	var decisions, actions []map[string]any
	for _, m := range lineNumRe.FindAllStringSubmatchIndex(user, -1) {
		n, _ := strconv.Atoi(user[m[2]:m[3]])
		if upTo > 0 && n > upTo {
			break
		}
		rest := user[m[1]:]
		text := strings.TrimSpace(rest[:strings.IndexByte(rest+"\n", '\n')])
		switch {
		case strings.HasPrefix(text, "Decision:"):
			decisions = append(decisions, map[string]any{"text": "Default index switches on Monday, p99 under **12 ms**", "line": n})
			continue
		case strings.HasPrefix(text, "Cleo owns"):
			actions = append(actions, map[string]any{"who": "Cleo", "what": "Send the capacity report", "by": "Thursday", "line": n})
			continue
		}
		name := strings.SplitN(text, " step ", 2)[0]
		if len(topics) == 0 || topics[len(topics)-1].Title != name {
			topics = append(topics, &topic{Title: name})
		}
		t := topics[len(topics)-1]
		t.lines = append(t.lines, n)
	}
	for _, t := range topics {
		for _, n := range []int{t.lines[0], t.lines[len(t.lines)-1]} {
			t.Points = append(t.Points, map[string]any{"text": fmt.Sprintf("%s: line %d", t.Title, n), "line": n})
		}
	}
	if len(topics) > 0 {
		topics[len(topics)-1].Decisions = decisions
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "topics": topics, "actions": actions})
	return string(raw)
}

// tokensModel is m keeping the longest answer each call may give.
type tokensModel struct {
	*funcModel
	max []int
}

func (m *tokensModel) JSONMax(ctx context.Context, system, user string, maxTokens int, out any) error {
	m.max = append(m.max, maxTokens)
	return m.funcModel.JSONMax(ctx, system, user, maxTokens, out)
}

// cappedMerge is how a model that keeps to the card's limits merges a long meeting (#28751): the first 10 topics
// discussed, at most 5 items each, and nothing from where the 11th starts on, actions and open questions included.
func cappedMerge(user string) string {
	type item struct {
		Text string `json:"text"`
		Line int    `json:"line"`
	}
	type note struct {
		section, title, text string
		line                 int
	}
	var notes []note
	section := ""
	for _, l := range strings.Split(user, "\n") {
		if i := strings.Index(l, "："); i > 0 && !strings.HasPrefix(l, "- ") {
			section = l[:i]
			continue
		}
		if m := noteLineRe.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			notes = append(notes, note{section, m[2], m[3], n})
		}
	}
	// The topics in the order first discussed; the 11th and later are left out, and so is anything after the 11th
	// starts.
	first := map[string]int{}
	for _, n := range notes {
		if n.section == "要点" || n.section == "决定" {
			if f, ok := first[n.title]; !ok || n.line < f {
				first[n.title] = n.line
			}
		}
	}
	var order []string
	for title := range first {
		order = append(order, title)
	}
	slices.SortFunc(order, func(a, b string) int { return first[a] - first[b] })
	stop := math.MaxInt
	if len(order) > 10 {
		stop, order = first[order[10]], order[:10]
	}
	type topic struct {
		Title     string `json:"title"`
		Points    []item `json:"points"`
		Decisions []item `json:"decisions"`
	}
	var topics []*topic
	for _, title := range order {
		topics = append(topics, &topic{Title: cmpOr(title, "general")})
	}
	var actions, open []item
	for _, n := range notes {
		if n.line >= stop {
			continue
		}
		switch n.section {
		case "要点", "决定":
			x := topics[slices.Index(order, n.title)]
			if len(x.Points)+len(x.Decisions) == 5 {
				continue
			}
			if n.section == "决定" {
				x.Decisions = append(x.Decisions, item{n.text, n.line})
			} else {
				x.Points = append(x.Points, item{n.text, n.line})
			}
		case "待办":
			actions = append(actions, item{n.text, n.line})
		case "未决":
			open = append(open, item{n.text, n.line})
		}
	}
	var acts []map[string]any
	for _, a := range actions {
		acts = append(acts, map[string]any{"what": a.Text, "line": a.Line})
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "headline": "The storage work moved on",
		"topics": topics, "actions": acts, "open": open})
	return string(raw)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// The minutes of a long meeting cover all of it (#28751): a merging call that keeps to the card's limits fills its
// topics with the first part and ends normally; the stretches it cites nothing of keep the parts' own items, the last
// section's decision (its figure bold) and action (with its owner and deadline) among them, under their part's topics
// on the summary card, and the log says which stretches. The merged minutes may be longer than a part's answer.
func TestMinutesLongMeetingKeepsItsEnd(t *testing.T) {
	var mu sync.Mutex
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") {
			return cappedMerge(user), nil
		}
		return partReply(user, 0), nil
	}}
	tokens := &tokensModel{funcModel: model}
	e := goldenEngine(t, tokens)
	var logs []string
	e.Logf = func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if len(model.calls) != 3 || !slices.Equal(tokens.max, []int{minutesTokens, minutesTokens, minutesMergeTokens}) {
		t.Fatalf("%d calls, want two parts and the merge; answers up to %v tokens", len(model.calls), tokens.max)
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	last := 0.0
	for _, p := range m.Points {
		last = max(last, p.At)
	}
	if end := u.Segments[len(u.Segments)-1].Start; last < end-5*60 {
		t.Errorf("the last point is at %.0f s of %.0f", last, end)
	}
	// Every 5 minutes of the meeting has a point.
	slots := map[int]bool{}
	for _, p := range m.Points {
		slots[int(p.At/300)] = true
	}
	for s := range int(u.Duration / 300) {
		if !slots[s] {
			t.Errorf("no point between minute %d and %d", s*5, s*5+5)
		}
	}
	at := func(line int) float64 { return u.Segments[line-1].Start }
	if !slices.ContainsFunc(m.Decisions, func(d recordingwire.MinutesPoint) bool { return d.At == at(441) && strings.Contains(d.Text, "12 ms") }) {
		t.Errorf("decisions %+v", m.Decisions)
	}
	if !slices.ContainsFunc(m.Actions, func(a recordingwire.MinutesAction) bool {
		return a.At == at(451) && a.Who == "Cleo" && a.By == "Thursday"
	}) {
		t.Errorf("actions %+v", m.Actions)
	}
	o := m.Overview
	if o == nil {
		t.Fatal("no summary card")
	}
	var bullets int
	var strong bool
	for _, g := range o.Groups {
		for _, tp := range g.Topics {
			for _, b := range tp.Bullets {
				bullets++
				if b.Decision && b.At == at(441) && slices.Contains(b.Strong, "12 ms") {
					strong = true
				}
			}
		}
	}
	if bullets != len(m.Points)+len(m.Decisions) || !strong {
		t.Errorf("card: %d bullets for %d points and %d decisions; the tail decision bold: %v", bullets, len(m.Points), len(m.Decisions), strong)
	}
	if !slices.ContainsFunc(logs, func(l string) bool {
		return strings.Contains(l, "left out what the parts noted at") && strings.Contains(l, "20:4")
	}) {
		t.Errorf("logs %q", logs)
	}
	writerstest.CheckOverview(t, m)
}

// A part's answer that stops well before the part's end is asked again for the rest of the part, as the same part,
// and both answers are merged (#28751); one that covers its part is not.
func TestMinutesPartStoppedEarly(t *testing.T) {
	var parts []string
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") {
			return mergeAll(user), nil
		}
		parts = append(parts, user)
		if n == 2 {
			return partReply(user, 360), nil // the second part (from line 302) stops at line 360, about minute 59 of 75
		}
		return partReply(user, 0), nil
	}}
	e := goldenEngine(t, model)
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if len(parts) != 3 {
		t.Fatalf("%d part calls, want 3", len(parts))
	}
	first := lineNumRe.FindStringSubmatch(parts[2])
	if first == nil || first[1] != "361" || !strings.Contains(parts[2], "This is part 2 of 2.") {
		t.Errorf("asked again for:\n%.300s", parts[2])
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Decisions) != 1 || len(m.Actions) != 1 || m.Actions[0].Who != "Cleo" {
		t.Errorf("decisions %+v actions %+v", m.Decisions, m.Actions)
	}
}

// mergeAll is a merging call that keeps every note, each in its part's topic.
func mergeAll(user string) string {
	type item struct {
		Text string `json:"text"`
		Line int    `json:"line"`
	}
	topics := map[string]*struct {
		Title     string `json:"title"`
		Points    []item `json:"points"`
		Decisions []item `json:"decisions"`
	}{}
	var order []string
	var actions []map[string]any
	section := ""
	for _, l := range strings.Split(user, "\n") {
		if i := strings.Index(l, "："); i > 0 && !strings.HasPrefix(l, "- ") {
			section = l[:i]
			continue
		}
		m := noteLineRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if section == "待办" {
			actions = append(actions, map[string]any{"who": "Cleo", "what": strings.TrimPrefix(m[3], "Cleo："), "by": "Thursday", "line": n})
			continue
		}
		title := cmpOr(m[2], "general")
		if topics[title] == nil {
			topics[title] = &struct {
				Title     string `json:"title"`
				Points    []item `json:"points"`
				Decisions []item `json:"decisions"`
			}{Title: title}
			order = append(order, title)
		}
		if section == "决定" {
			topics[title].Decisions = append(topics[title].Decisions, item{m[3], n})
		} else {
			topics[title].Points = append(topics[title].Points, item{m[3], n})
		}
	}
	var list []any
	for _, title := range order {
		list = append(list, topics[title])
	}
	raw, _ := json.Marshal(map[string]any{"title": "Weekly storage sync", "topics": list, "actions": actions})
	return string(raw)
}

// The minutes' attendees are who the meeting platform says joined, when it says (#28751): not the invite's rooms or
// people who never came, and not someone the model only heard named; the prompt gives the model the same people.
// Without that list the calendar's attendees and the people the transcript names are as before.
func TestMinutesAttendeesAreWhoJoined(t *testing.T) {
	m := &captureModel{reply: minutesReply}
	e := goldenEngine(t, m)
	now := time.Date(2026, 11, 10, 16, 0, 0, 0, goldenZone)
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	texts := []string{"大家好，今天评审导出", "Ada 说导出超过 4 MB 的条目会被丢掉", "那这一版先保留上限", "Bo 你周五前补上回归测试", "上限按条还是按录音算还没定"} // i18n-ignore: transcript fixture
	joined := meetingUpload(1, start, texts...)
	joined.Device = recordingwire.DeviceLark
	joined.Calendar = &recordingwire.RecordingCalendar{Title: "Export review", Attendees: []string{"Ada", "Room 4F-12", "Cy"}}
	joined.Capture = &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "70001", Participants: []string{" Ada ", "Dana", "Ada", ""}}
	putRecording(t, e, recID, joined, now)
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	user := m.calls[0][1]
	if !strings.Contains(user, "实际参会的人（会议记录）：Ada、Dana\n") || strings.Contains(user, "日历上的参会人") { // i18n-ignore: the prompt's words
		t.Errorf("prompt:\n%s", user)
	}
	got, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Attendees, []string{"Ada", "Dana"}) {
		t.Errorf("attendees %q", got.Attendees)
	}
	// The action's owner is still named from the transcript.
	if len(got.Actions) == 0 || got.Actions[0].Who != "Bo" {
		t.Errorf("actions %+v", got.Actions)
	}
	m.calls = nil
	invited := meetingUpload(1, start.Add(3*time.Hour), texts...)
	invited.Calendar = &recordingwire.RecordingCalendar{Title: "Export review", Attendees: []string{"Ada", "Cy"}}
	putRecording(t, e, recID2, invited, now.Add(4*time.Hour))
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("wrote %d", n)
	}
	if got, _ := e.Store.ReadMinutes(recID2); got == nil || !slices.Equal(got.Attendees, []string{"Ada", "Cy", "Bo"}) {
		t.Errorf("calendar attendees %+v", got)
	}
}

// A meeting read in one call whose answer stops well before its end has the rest asked for as part 2 of 2, then both
// merged (#28751). A rest whose answer can't be used (refused) leaves the first answer as the minutes; a rest or a
// merge that can't be had now (the gateway overloaded) leaves the minutes pending for a later round, as any part does,
// rather than storing them without their end.
func TestMinutesOneCallStoppedEarly(t *testing.T) {
	overloaded := errors.New("ai: HTTP 503: overloaded")
	for _, c := range []struct {
		name            string
		restErr, mrgErr error
		calls           int
		wrote           bool
		tail            bool
	}{
		{"merged", nil, nil, 3, true, true},
		{"rest refused", ai.ErrRefused, nil, 2, true, false},
		{"rest unreachable", overloaded, nil, 2, false, false},
		{"merge unreachable", nil, overloaded, 3, false, false},
	} {
		var users []string
		model := &funcModel{f: func(n int, system, user string) (string, error) {
			users = append(users, user)
			switch {
			case strings.Contains(system, "已经分段整理过"): // i18n-ignore: the merging prompt's words
				if c.mrgErr != nil {
					return "", c.mrgErr
				}
				return mergeAll(user), nil
			case n == 1:
				return partReply(user, 40), nil // stops at minute 6 of 20
			case c.restErr != nil:
				return "", c.restErr
			}
			return partReply(user, 0), nil
		}}
		e := goldenEngine(t, model)
		start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
		u := longMeeting(start)
		u.Segments = u.Segments[:120] // 20 minutes at 10 s a line: one call
		for i := range u.Segments {
			u.Segments[i].Start, u.Segments[i].End = float64(i*10), float64(i*10)
		}
		u.Segments[110].Text = "Cleo owns the capacity report end to end and sends it by Thursday."
		u.Duration = 1200
		putRecording(t, e, recID, u, start.Add(2*time.Hour))
		if n := e.WriteMinutes(context.Background(), 1); (n == 1) != c.wrote {
			t.Fatalf("%s: wrote %d", c.name, n)
		}
		if len(users) != c.calls || !strings.Contains(users[1], "This is part 2 of 2.") || lineNumRe.FindStringSubmatch(users[1])[1] != "41" {
			t.Fatalf("%s: %d calls", c.name, len(users))
		}
		if !c.wrote {
			if r := recordingNow(t, e, recID); r.MinutesState != recordingwire.MinutesPending || r.MinutesFails != 0 {
				t.Errorf("%s: %q after %d unusable answers", c.name, r.MinutesState, r.MinutesFails)
			}
			continue
		}
		m, err := e.Store.ReadMinutes(recID)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(m.Actions) == 1 && m.Actions[0].Who == "Cleo"; got != c.tail {
			t.Errorf("%s: actions %+v", c.name, m.Actions)
		}
	}
}

// A merging call whose answer can't be used even with fewer notes (cut off at its output limit) leaves the minutes
// to the parts' own answers instead of none (#28751), their topics on the card when they fit; another unusable answer
// (refused) does so only at the last try, the earlier ones counted as before; a merge that can't be reached (an HTTP
// error) still leaves the minutes pending.
func TestMinutesMergeUnusableKeepsTheParts(t *testing.T) {
	for _, mergeErr := range []error{fmt.Errorf("%w (max_tokens 6000)", ai.ErrTruncated), ai.ErrRefused, errors.New("ai: HTTP 503: overloaded")} {
		var merges int
		model := &funcModel{f: func(n int, system, user string) (string, error) {
			if strings.Contains(system, "已经分段整理过") { // i18n-ignore: the merging prompt's words
				merges++
				return "", mergeErr
			}
			return partReply(user, 0), nil
		}}
		e := goldenEngine(t, model)
		var logs []string
		e.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
		u := longMeeting(start)
		putRecording(t, e, recID, u, start.Add(2*time.Hour))
		wrote := e.WriteMinutes(context.Background(), 1)
		switch {
		case errors.Is(mergeErr, ai.ErrRefused):
			for try := 2; try <= recordingwire.MinutesTries && wrote == 0; try++ {
				if r := recordingNow(t, e, recID); r.MinutesState != recordingwire.MinutesPending || r.MinutesFails != try-1 {
					t.Fatalf("refused, try %d: %q after %d unusable answers", try, r.MinutesState, r.MinutesFails)
				}
				wrote = e.WriteMinutes(context.Background(), 1)
			}
			if wrote != 1 || merges != recordingwire.MinutesTries {
				t.Fatalf("refused: wrote %d after %d merges", wrote, merges)
			}
		case !errors.Is(mergeErr, ai.ErrTruncated):
			if wrote != 0 || recordingNow(t, e, recID).MinutesState != recordingwire.MinutesPending {
				t.Errorf("%v: wrote %d", mergeErr, wrote)
			}
			continue
		case wrote != 1 || merges != 2:
			t.Fatalf("wrote %d after %d merges", wrote, merges)
		}
		m, err := e.Store.ReadMinutes(recID)
		if err != nil {
			t.Fatal(err)
		}
		last := 0.0
		for _, p := range m.Points {
			last = max(last, p.At)
		}
		// 15 topics are more than the card takes: the minutes are the lists, as before the card (#6563).
		if last < u.Segments[len(u.Segments)-1].Start-5*60 || len(m.Decisions) != 1 || len(m.Actions) != 1 || m.Overview != nil {
			t.Errorf("last point at %.0f s, decisions %+v, actions %+v, card %v", last, m.Decisions, m.Actions, m.Overview != nil)
		}
		if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "the parts' own notes are the minutes") }) {
			t.Errorf("logs %q", logs)
		}
	}
}

// A merging call whose answer cites none of the notes (an unrelated or made-up one) is unusable, not a frame to fill
// in from the parts: the first two tries count as before, and the last leaves the minutes to the parts' own answers,
// without the made-up headline or title (#28751).
func TestMinutesMergeCitesNothing(t *testing.T) {
	model := &funcModel{f: func(n int, system, user string) (string, error) {
		if strings.Contains(system, "已经分段整理过") { // i18n-ignore: the merging prompt's words
			return `{"title":"Made up","headline":"A made-up headline","topics":[{"title":"Bogus","points":[{"text":"fake","line":9999}]}]}`, nil
		}
		return partReply(user, 0), nil
	}}
	e := goldenEngine(t, model)
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	u := longMeeting(start)
	u.Title = ""
	putRecording(t, e, recID, u, start.Add(2*time.Hour))
	for try := 1; try < recordingwire.MinutesTries; try++ {
		if n := e.WriteMinutes(context.Background(), 1); n != 0 {
			t.Fatalf("try %d: wrote %d", try, n)
		}
		if r := recordingNow(t, e, recID); r.MinutesState != recordingwire.MinutesPending || r.MinutesFails != try {
			t.Fatalf("try %d: %q after %d unusable answers", try, r.MinutesState, r.MinutesFails)
		}
	}
	if n := e.WriteMinutes(context.Background(), 1); n != 1 {
		t.Fatalf("last try: wrote %d", n)
	}
	m, err := e.Store.ReadMinutes(recID)
	if err != nil {
		t.Fatal(err)
	}
	if m.ModelTitle == "Made up" || m.Overview != nil && m.Overview.Headline != "" || len(m.Decisions) != 1 || len(m.Actions) != 1 {
		t.Errorf("title %q model title %q card %+v decisions %+v actions %+v", m.Title, m.ModelTitle, m.Overview, m.Decisions, m.Actions)
	}
	for _, p := range m.Points {
		if p.Text == "fake" {
			t.Errorf("a made-up point: %+v", p)
		}
	}
}

// Each capture upload says who joined as the capture knows it then: a room named before it was known as one is gone
// from the stored participants once a later upload leaves it out, even when nobody else is left (#28751).
func TestCaptureParticipantsAreReplaced(t *testing.T) {
	e := goldenEngine(t, &funcModel{f: func(int, string, string) (string, error) { return "{}", nil }})
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, goldenZone)
	for rev, participants := range [][]string{{"Room 4F-12"}, nil} {
		u := meetingUpload(int64(rev+1), start, "first line")
		u.Complete, u.EndedAt = false, nil
		u.Device = recordingwire.DeviceLark
		u.Capture = &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "70001", Participants: participants}
		putRecording(t, e, recID, u, start.Add(time.Minute))
		m, _, err := e.MeetingRead(recID)
		if err != nil {
			t.Fatal(err)
		}
		if m.Capture == nil || !slices.Equal(m.Capture.Participants, participants) {
			t.Errorf("revision %d: capture %+v", rev+1, m.Capture)
		}
	}
}
