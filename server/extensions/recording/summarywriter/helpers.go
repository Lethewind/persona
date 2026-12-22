package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	livealgo "github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	swprompt "github.com/nwverse/persona/server/extensions/recording/summarywriter/prompts"
)

// listRecordingIDs pages through every domain id. The List snapshot only
// carries DomainID/Revision in the mem store; production returns snapshots.
func (s *Service) listRecordingIDs(ctx context.Context) ([]kbdoc.DomainID, error) {
	var out []kbdoc.DomainID
	cursor := ""
	for {
		page, err := s.store.List(ctx, kbdoc.ListQuery{Cursor: cursor, Limit: kbdoc.MaxListLimit})
		if err != nil {
			return nil, err
		}
		for _, snap := range page.Items {
			if snap.DomainID != "" {
				out = append(out, snap.DomainID)
			}
		}
		if !page.More || page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

type dueItem struct {
	id kbdoc.DomainID
	m  *Meta
}

func sortDueNewest(todo []dueItem) {
	sort.SliceStable(todo, func(i, j int) bool {
		return todo[i].m.StartedAt.After(todo[j].m.StartedAt)
	})
}

// recordingEndTime mirrors recordingwire.RecordingEnd: EndedAt when later than
// start+duration, else start+duration (at least a minute).
func recordingEndTime(m *Meta) time.Time {
	end := m.StartedAt.Add(time.Duration(m.Duration * float64(time.Second)))
	if !m.EndedAt.IsZero() && m.EndedAt.After(end) {
		end = m.EndedAt
	}
	if end.Before(m.StartedAt.Add(time.Minute)) {
		end = m.StartedAt.Add(time.Minute)
	}
	return end
}

func calendarTitle(m *Meta) string {
	if m.Calendar != nil && m.Calendar.Title != "" {
		return m.Calendar.Title
	}
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

func meetingName(m *Meta) string {
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

func calendarLocation(m *Meta) string {
	if m.Calendar != nil {
		return m.Calendar.Location
	}
	return ""
}

func calendarAttendees(m *Meta) []string {
	if m.Calendar != nil {
		return m.Calendar.Attendees
	}
	return nil
}

func (s *Service) recordingTitle(m *Meta) string {
	if m.Title != "" {
		return m.Title
	}
	return calendarTitle(m)
}

// deriveName recomputes meta.name with the docwriter precedence.
func deriveName(m *Meta, zone *time.Location) string {
	switch {
	case m.Renamed != "":
		return m.Renamed
	case m.Title != "":
		if m.Calendar != nil && m.Calendar.Title == m.Title {
			return calendarTitle(m)
		}
		return m.Title
	case m.Kind == KindDay:
		return "全天录音 " + m.Day
	case calendarTitle(m) != "":
		return calendarTitle(m)
	case m.AITitle != "":
		return m.AITitle
	}
	if m.Kind == KindDay {
		return "全天录音 " + m.Day
	}
	return "录音 " + m.StartedAt.In(zone).Format("2006-01-02 15:04")
}

func (s *Service) promptOwner(m *Meta, lang string, photos *materialalgo.PhotoBook, arts *materialalgo.ArtifactBook) swprompt.Owner {
	name := s.ownerName
	if name == "" {
		name = "档案主人"
	}
	return swprompt.Owner{
		Owner:        name,
		Language:     languagePromptName(m.Language),
		Artifacts:    arts != nil && len(arts.Artifacts) > 0,
		Online:       m.Device == "lark",
		PersonaSpoke: false,
	}
}

func minutesPeople(m *Meta) ([]string, bool) {
	var people []string
	if m.Calendar != nil {
		people = append(people, m.Calendar.Attendees...)
	}
	if m.Meeting != nil && m.Meeting.Name != "" {
		// The matched meeting reference is a name hint, not an attendee list.
	}
	return people, false
}

func referenceSources(arts *materialalgo.ArtifactBook) []minutesalgo.ReferenceSource {
	if arts == nil {
		return nil
	}
	out := make([]minutesalgo.ReferenceSource, 0, len(arts.Artifacts))
	for _, a := range arts.Artifacts {
		out = append(out, minutesalgo.ReferenceSource{
			N: a.N, Kind: minutesalgo.ArtifactKind(a.Kind), Title: a.Title, URL: a.URL,
			Sharer: a.Sharer, At: a.At, HasImage: a.HasImage, UnreadableReason: a.UnreadableReason,
		})
	}
	return out
}

func citedSet(m *minutesalgo.Minutes) map[int]bool {
	out := map[int]bool{}
	add := func(n int) {
		if n > 0 {
			out[n] = true
		}
	}
	for _, p := range m.Points {
		add(p.Artifact)
	}
	for _, d := range m.Decisions {
		add(d.Artifact)
	}
	for _, a := range m.Actions {
		add(a.Artifact)
	}
	for _, o := range m.Open {
		add(o.Artifact)
	}
	if o := m.Overview; o != nil {
		for _, c := range o.Conclusions {
			add(c.Artifact)
		}
		for _, g := range o.Groups {
			for _, t := range g.Topics {
				for _, b := range t.Bullets {
					add(b.Artifact)
				}
			}
		}
	}
	return out
}

// keepTodosOnBuilt maps confirmed to-do ids from the previous minutes onto the
// new actions by task key and returns them keyed by new action index.
func keepTodosOnBuilt(built *minutesalgo.Minutes, old *minutesDoc) []string {
	oldActions := make([]minutesalgo.TodoAction, 0, len(old.Actions))
	for _, a := range old.Actions {
		oldActions = append(oldActions, minutesalgo.TodoAction{Who: a.Who, What: a.What, TodoID: minutesalgo.TodoID(a.TodoID)})
	}
	newActions := make([]minutesalgo.TodoAction, 0, len(built.Actions))
	for _, a := range built.Actions {
		newActions = append(newActions, minutesalgo.TodoAction{Who: a.Who, What: a.What})
	}
	minutesalgo.KeepTodos(newActions, oldActions)
	out := make([]string, len(newActions))
	for i := range newActions {
		out[i] = string(newActions[i].TodoID)
	}
	return out
}

func livealgoTitleLine(s string) string { return livealgo.TitleLine(s) }

// mergeMinutes runs the long-meeting merge call and the cover/join fallbacks.
func (s *Service) mergeMinutes(
	ctx context.Context,
	owner swprompt.Owner,
	meeting swprompt.MeetingInput,
	collected []collectedPart,
	start time.Time,
	zone *time.Location,
	m *Meta,
) (minutesalgo.Answer, []minutesalgo.Line, error) {
	build := func(each int) (swprompt.MinutesMergeInput, []minutesalgo.Line) {
		merge := swprompt.MinutesMergeInput{Meeting: meeting}
		merge.Meeting.Transcript = ""
		var allRead []minutesalgo.Line
		debateLimit := max(2, minutesMergeDebate/len(collected))
		for idx, ca := range collected {
			allRead = append(allRead, ca.lines...)
			part := minutesalgo.NotesForMerge(idx+1, ca.answer, ca.lines, start, zone, each)
			if len(part.Debates) > debateLimit {
				part.Debates = part.Debates[:debateLimit]
			}
			merge.Parts = append(merge.Parts, mergePartToPrompt(part))
		}
		return merge, minutesalgo.NotedLines(allRead, mergePartsToAlgo(merge.Parts))
	}
	each := max(2, minutesMergeItems/len(collected))
	mergeInput, mergedRead := build(each)
	raw, err := s.completeJSON(ctx, PurposeMeetingMinutes, swprompt.MinutesMergeSystem(owner), swprompt.MinutesMergeUser(mergeInput), minutesMergeTokens)
	if err != nil {
		return minutesalgo.Answer{}, nil, err
	}
	merged, err := decodeMinutesAnswer(raw)
	if err != nil {
		return minutesalgo.Answer{}, nil, err
	}
	// Zero citations in the merge means unusable.
	if at, _ := minutesalgo.TimesOf(mergedRead).Cited(merged); len(at) == 0 {
		return minutesalgo.Answer{}, nil, minutesalgo.ErrMinutesUnusable
	}
	merged, mergedRead, _ = minutesalgo.CoverParts(merged, mergedRead, algoParts(collected))
	return merged, mergedRead, nil
}

func mergePartToPrompt(p minutesalgo.MergePart) swprompt.MinutesPart {
	out := swprompt.MinutesPart{Part: p.Part, From: p.From, To: p.To, Where: p.Where, Attendees: p.Attendees}
	note := func(n minutesalgo.MergeNote) swprompt.Note {
		return swprompt.Note{Line: n.Line, Photo: n.Photo, Artifact: n.Artifact, Text: n.Text,
			Who: n.Who, By: n.By, DueDate: n.DueDate, Topic: n.Topic, Speaker: n.Speaker}
	}
	for _, n := range p.Points {
		out.Points = append(out.Points, note(n))
	}
	for _, n := range p.Decisions {
		out.Decisions = append(out.Decisions, note(n))
	}
	for _, n := range p.Actions {
		out.Actions = append(out.Actions, note(n))
	}
	for _, n := range p.Open {
		out.Open = append(out.Open, note(n))
	}
	for _, d := range p.Debates {
		out.Debates = append(out.Debates, mergeDebateToPrompt(d))
	}
	return out
}

func mergeDebateToPrompt(d minutesalgo.MergeDebate) swprompt.Debate {
	out := swprompt.Debate{Question: d.Question, Topic: d.Topic, Settled: d.Settled,
		OutcomeText: d.OutcomeText, OutcomeLine: d.OutcomeLine}
	for _, p := range d.Positions {
		pd := swprompt.DebatePosition{Line: p.Line, Stance: p.Stance, Who: p.Who, Speaker: p.Speaker, Holder: p.Holder}
		for _, a := range p.Also {
			pd.Also = append(pd.Also, swprompt.DebateAlso{Line: a.Line, Speaker: a.Speaker, Holder: a.Holder})
		}
		out.Positions = append(out.Positions, pd)
	}
	return out
}

func mergePartsToAlgo(parts []swprompt.MinutesPart) []minutesalgo.NotedPart {
	// NotedLines needs the merge parts in algorithm shape; NotesForMerge output
	// already is that shape, but the prompt slice is a rendering DTO. Rebuild a
	// minimal noted projection from the prompt notes' citations.
	out := make([]minutesalgo.NotedPart, 0, len(parts))
	for _, p := range parts {
		np := minutesalgo.NotedPart{}
		add := func(n swprompt.Note) {
			np.Points = append(np.Points, minutesalgo.NotedCitation{Line: n.Line, Photo: n.Photo, Artifact: n.Artifact})
		}
		for _, n := range p.Points {
			add(n)
		}
		for _, n := range p.Decisions {
			add(n)
		}
		for _, n := range p.Actions {
			add(n)
		}
		for _, n := range p.Open {
			add(n)
		}
		for _, d := range p.Debates {
			nd := minutesalgo.NotedDebate{OutcomeLine: d.OutcomeLine}
			for _, pos := range d.Positions {
				npos := minutesalgo.NotedPosition{Line: pos.Line}
				for _, al := range pos.Also {
					npos.Also = append(npos.Also, minutesalgo.NotedAlso{Line: al.Line})
				}
				nd.Positions = append(nd.Positions, npos)
			}
			np.Debates = append(np.Debates, nd)
		}
		out = append(out, np)
	}
	return out
}

func algoParts(collected []collectedPart) []minutesalgo.Part {
	out := make([]minutesalgo.Part, 0, len(collected))
	for _, c := range collected {
		out = append(out, minutesalgo.Part{Lines: c.lines, Answer: c.answer})
	}
	return out
}

var errMinutesTodosNoop = errors.New("minutes todos unchanged")

// SetMinutesTodos records confirmed to-do ids against minutes version. When
// version matches the stored minutes the action ids are used directly;
// otherwise byTask maps "who\x00what" keys for a newer minutes generation.
func (s *Service) SetMinutesTodos(ctx context.Context, id string, version int, todos, byTask map[string]string) (*minutesDoc, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	var updated minutesDoc
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		_, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		raw, rerr := s.loadPart(ctx, did, kbdoc.DocMinutes)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if len(raw) == 0 {
			return kbdoc.Commit{}, ErrNotFound
		}
		var doc minutesDoc
		if uerr := json.Unmarshal(raw, &doc); uerr != nil {
			return kbdoc.Commit{}, uerr
		}
		changed := false
		switch {
		case doc.Version == version:
			for i := range doc.Actions {
				if t := todos[doc.Actions[i].ID]; t != "" && doc.Actions[i].TodoID != t {
					doc.Actions[i].TodoID, changed = t, true
				}
			}
		case byTask != nil:
			for i := range doc.Actions {
				key := minutesalgo.TodoKey(doc.Actions[i].Who, doc.Actions[i].What)
				if t := byTask[key]; t != "" && doc.Actions[i].TodoID == "" {
					doc.Actions[i].TodoID, changed = t, true
				}
			}
		default:
			return kbdoc.Commit{}, ErrMinutesStale
		}
		updated = doc
		if !changed {
			return kbdoc.Commit{}, errMinutesTodosNoop
		}
		// Re-render is not needed for todo ids; commit the updated minutes doc
		// against the current record revision.
		docRaw, eerr := encodeDoc(&doc)
		if eerr != nil {
			return kbdoc.Commit{}, eerr
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMinutes, Content: docRaw}},
		}, nil
	})
	if err != nil && !errors.Is(err, errMinutesTodosNoop) {
		return nil, err
	}
	return &updated, nil
}
