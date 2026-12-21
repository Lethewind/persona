package writers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	ai "github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

var (
	// ErrMinutesStale: the minutes were written again since the version a request names.
	ErrMinutesStale = errors.New("the minutes changed since; read them again")
	// ErrRecordingIncomplete: the transcript is not complete yet, so there is nothing to make minutes of.
	ErrRecordingIncomplete = recordingwire.ErrRecordingIncomplete
	// errMinutesUnusable: the model answered, but nothing in it cites the transcript (or a photo).
	errMinutesUnusable = errors.New("no item of the answer cites a transcript line")
)

// putMinutes writes minutes.json and minutes.md of recording id, unless it was deleted meanwhile (false then). The
// caller holds recMu.
func (s *store) putMinutes(id string, m *Minutes) (bool, error) {
	if s.readOnly {
		return false, ErrReadOnly
	}
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	return s.putMinutesLocked(id, m)
}

// putMinutesLocked writes minutes.json and minutes.md of recording id, unless it was deleted meanwhile (false then).
// The caller holds recMu and recFilesMu.
func (s *store) putMinutesLocked(id string, m *Minutes) (bool, error) {
	if s.readOnly {
		return false, ErrReadOnly
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false, err
	}
	if err := s.recoverRecordingLocked(id); err != nil {
		return false, err
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	// writeFile makes missing directories: a recording deleted meanwhile must stay gone.
	if _, err := os.Stat(s.path(KindRecording, id, "meta.json")); err != nil {
		return false, nil
	}
	if err := s.writeFile(s.path(KindRecording, id, "minutes.json"), append(raw, '\n')); err != nil {
		return false, err
	}
	if err := s.writeFile(s.path(KindRecording, id, "minutes.md"), []byte(strings.TrimSpace(m.Markdown)+"\n")); err != nil {
		return false, err
	}
	return true, nil
}

// AskMinutes has recording id's minutes made (again) at the next round, whatever its kind: ErrNotFound when there is
// no such recording, ErrTranscriptExpired once it was trimmed, ErrRecordingIncomplete before its transcript is
// complete, and also for a complete one with no text (409 as well: there is nothing to make minutes of, and its
// minutes_state stays absent). A day recording gets its recap instead (askDayRecap): it never becomes a meeting.
func (e *engine) AskMinutes(rawID string) error { return e.askMinutes(rawID, false) }

// AskMinutesSilent is AskMinutes with the optional silent recap-refresh flag. Meetings ignore it; for a day recording
// it only keeps a new historical/next-day recap from arming a push and never downgrades an already non-silent due.
func (e *engine) AskMinutesSilent(rawID string, silent bool) error {
	return e.askMinutes(rawID, silent)
}

func (e *engine) askMinutes(rawID string, silent bool) error {
	if e.Store.ReadOnly() {
		return ErrReadOnly
	}
	id, ok := RecordingID(rawID)
	if !ok {
		return ErrNotFound
	}
	st := e.Store
	st.recMu.Lock()
	defer st.recMu.Unlock()
	r, ok := st.Recording(id)
	if !ok {
		return ErrNotFound
	}
	if r.Trimmed() {
		return ErrTranscriptExpired
	}
	if r.Kind == RecordingDay {
		return e.askDayRecap(r, silent)
	}
	if !r.Complete || r.Chars == 0 {
		return ErrRecordingIncomplete
	}
	r.MinutesAsked, r.MatchedRev = true, 0
	remakeMinutes(r)
	return st.putEntity(KindRecording, string(r.ID), r, &r.Tagging, false)
}

// remakeMinutes has r's minutes made again at the next round (the caller holds recMu and writes r): minutes a model
// call running now brings don't settle it (MinutesAsks), and the minutes kept show meanwhile.
func remakeMinutes(r *Recording) {
	r.MinutesRev = 0
	clearMinutesFailures(r)
	r.MinutesAsks++
	planMinutes(r)
}

// quietMinutes: the minutes being made now are made again only because a photo changed: not pushed once written
// (photosRemake).
func quietMinutes(r *Recording) bool { return r.MinutesQuiet > 0 && r.MinutesQuiet == r.MinutesAsks }

// SetMinutesTodos records the to-dos made of actions (action id → to-do id) in version of recording id's minutes;
// ErrNotFound without minutes. Minutes written again since get them by task instead (byTask: MinutesTaskKey → to-do
// id), on their actions without one; without byTask that is ErrMinutesStale.
func (e *engine) SetMinutesTodos(rawID string, version int, todos, byTask map[string]string) (*Minutes, error) {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil, ErrNotFound
	}
	st := e.Store
	st.recMu.Lock()
	defer st.recMu.Unlock()
	m, err := st.ReadMinutes(id)
	if err != nil {
		return nil, err
	}
	changed := false
	switch {
	case m.Version == version:
		for i := range m.Actions {
			if t, ok := todos[m.Actions[i].ID]; ok && t != "" && m.Actions[i].TodoID != t {
				m.Actions[i].TodoID, changed = t, true
			}
		}
	case byTask == nil:
		return m, ErrMinutesStale
	default:
		for i, a := range m.Actions {
			if t := byTask[MinutesTaskKey(a)]; t != "" && a.TodoID == "" {
				m.Actions[i].TodoID, changed = t, true
			}
		}
	}
	if !changed {
		return m, nil
	}
	if ok, err := st.putMinutes(id, m); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrNotFound
	}
	st.notify(KindRecording, id, "summary")
	return m, nil
}

// WriteMinutes matches complete recordings to the calendar and writes the minutes of up to max meetings that need
// them, newest first; how many it wrote. With no model, or the model paused or unreachable, they stay pending. One
// whose last try ran out of time waits for its next (minutes_timeout.go).
func (e *engine) WriteMinutes(ctx context.Context, max int) int {
	if e.Store.ReadOnly() {
		return 0
	}
	now := e.now()
	e.matchRecordings(now)
	if e.Model == nil && e.ModelFor == nil {
		return 0
	}
	var todo []*Recording
	for _, r := range e.Store.Recordings() {
		// In hub mode they wait for the final transcript (at most minutesHubWait after the complete upload), then for
		// speaker separation while speakers.state is waiting (up to SpeakersWaitDeadline).
		if r.Complete && r.Chars > 0 && r.MinutesState == MinutesPending && !minutesWaiting(r, now) && !r.Trimmed() &&
			!transcriptionHolds(r, now) && !speakersHolds(r, now) {
			todo = append(todo, r)
		}
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].StartedAt.After(todo[j].StartedAt) })
	n := 0
	for i, r := range todo {
		if i >= max || ctx.Err() != nil { // at most max tried a round, written or not
			break
		}
		jctx, cancel := context.WithTimeout(ctx, minutesJobTimeout)
		err := e.writeMinutes(jctx, string(r.ID))
		cancel()
		if err == nil {
			n++
			continue
		}
		e.logf("recording %s: minutes: %v", r.ID, err)
		switch {
		case timedOut(ctx, err):
			// Slow, not wrong: tried again at a later round with more time, the others first meanwhile.
			e.minutesTimedOut(ctx, string(r.ID), r.Revision, time.Now())
		case unusableAnswer(err):
			e.minutesFailed(ctx, string(r.ID), r.Revision, err)
		default:
			return n // the model is paused or unreachable: the others would fail alike; still pending next round
		}
	}
	return n
}

// unusableAnswer: the model answered but the answer can't make minutes (counted towards failed); anything else (no
// connection, paused, an HTTP error) leaves them pending.
func unusableAnswer(err error) bool {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.Is(err, errMinutesUnusable) || errors.Is(err, ai.ErrNoObject) || errors.Is(err, ai.ErrUnterminated) || errors.Is(err, ai.ErrTruncated) ||
		errors.Is(err, ai.ErrRefused) || errors.As(err, &syntax) || errors.As(err, &typ)
}

// minutesFailReasonFor maps a terminal unusable minutes error to a structured failure reason.
func minutesFailReasonFor(err error) MinutesFailReason {
	switch {
	case errors.Is(err, ai.ErrTruncated):
		return MinutesFailTruncated
	case errors.Is(err, ai.ErrRefused):
		return MinutesFailRefused
	default:
		return MinutesFailUnusable
	}
}

// jsonMaxNoThinking disables extended thinking when the underlying model supports it, falling back to JSONMax for test fakes.
func jsonMaxNoThinking(ctx context.Context, m Model, system, user string, maxTokens int, out any) error {
	type noThinkingModel interface {
		JSONMaxNoThinking(ctx context.Context, system, user string, maxTokens int, out any) error
	}
	if nt, ok := m.(noThinkingModel); ok {
		return nt.JSONMaxNoThinking(ctx, system, user, maxTokens, out)
	}
	return m.JSONMax(ctx, system, user, maxTokens, out)
}

// minutesFailed counts an unusable answer for revision rev of recording id. Minutes that end failed from a final
// transcript take the hub's audio with them, record the structured reason, and tell MinutesFailed once.
func (e *engine) minutesFailed(ctx context.Context, id string, rev int64, cause error) {
	st := e.Store
	st.recMu.Lock()
	r, ok := st.Recording(id)
	if !ok || r.Revision != rev {
		st.recMu.Unlock()
		return
	}
	wasFailed := r.MinutesState == MinutesFailed
	minutesFailuresFor(r, rev)
	r.MinutesFails++
	planMinutes(r)
	if r.MinutesState == MinutesFailed {
		r.MinutesFailReason = minutesFailReasonFor(cause)
	}
	becameFailed := !wasFailed && r.MinutesState == MinutesFailed
	drop := r.MinutesState == MinutesFailed && transcriptionDone(r)
	err := st.putEntity(KindRecording, string(r.ID), r, &r.Tagging, false)
	if err == nil && becameFailed {
		st.notify(KindRecording, string(r.ID), "metadata")
	}
	snap := *r
	st.recMu.Unlock()
	e.dropAudioAfterMinutes(id, drop)
	if err == nil && becameFailed && e.MinutesFailed != nil {
		e.MinutesFailed(ctx, snap)
	}
}

// dropAudioAfterMinutes deletes recording id's hub-mode audio when drop (the minutes from its final transcript are
// written, or ended failed). The caller holds none of the store's locks.
func (e *engine) dropAudioAfterMinutes(id string, drop bool) {
	if !drop {
		return
	}
	if err := e.dropAudio(id, ErrTranscriptionFinal); err != nil {
		e.logf("recording %s: audio after the minutes: %v", id, err)
	}
}

// matchRecordings links each complete recording not matched at its current revision to the calendar item it overlaps
// and to the imported meeting it overlaps; one that no calendar item overlaps is looked at again until
// minutesMatchWait after it ended, and one matched without an imported meeting until minutesImportWait (#8872).
func (e *engine) matchRecordings(now time.Time) {
	var due, late []string
	for _, r := range e.Store.Recordings() {
		if !r.CanMatchCalendar() {
			continue
		}
		if r.MatchedRev < r.Revision {
			due = append(due, string(r.ID))
		} else if r.ImportedMeeting == nil && now.Sub(recordingEnd(r)) < minutesImportWait {
			late = append(late, string(r.ID))
		}
	}
	if len(due) == 0 && len(late) == 0 {
		return
	}
	events, meetings := e.Store.Items(KindEvent), e.Store.Items(KindMeeting)
	st := e.Store
	for _, id := range due {
		st.recMu.Lock()
		r, ok := st.Recording(id)
		if ok && r.CanMatchCalendar() && r.MatchedRev < r.Revision {
			for _, old := range []*MeetingRef{r.Meeting, r.ImportedMeeting} {
				if old != nil {
					r.Items = removeStrings(r.Items, []string{string(old.Kind) + "/" + string(old.ID)})
				}
			}
			it := matchCalendar(r, events, meetings)
			if it == nil && r.Meeting == nil && now.Sub(recordingEnd(r)) < minutesMatchWait {
				st.recMu.Unlock()
				continue // nothing yet: maybe at the next collection of calendar items
			}
			r.Meeting = nil
			if it != nil {
				r.Meeting = &MeetingRef{Kind: recordingwire.MeetingRefKind(it.Kind), ID: recordingwire.ItemID(it.ID), Name: oneLine(it.Title)}
				r.Items = addUnique(r.Items, it.Kind+"/"+it.ID)
			}
			r.ImportedMeeting = nil
			linkImported(r, matchCalendar(r, meetings))
			r.MatchedRev = r.Revision
			r.Name = st.recordingName(r)
			planMinutes(r)
			if st.putEntity(KindRecording, string(r.ID), r, &r.Tagging, false) == nil {
				e.index(KindRecording, string(r.ID), r.Name, r.Tagging, r.OneLine, r.StartedAt)
			}
		}
		st.recMu.Unlock()
	}
	// An imported meeting that came after the match: linked alone, the calendar match and the minutes left as they are.
	for _, id := range late {
		st.recMu.Lock()
		r, ok := st.Recording(id)
		if ok && r.CanMatchCalendar() && r.MatchedRev >= r.Revision && r.ImportedMeeting == nil {
			if it := matchCalendar(r, meetings); it != nil {
				linkImported(r, it)
				if err := st.putEntity(KindRecording, string(r.ID), r, &r.Tagging, false); err != nil {
					e.logf("recording %s: link the imported meeting: %v", id, err)
				}
			}
		}
		st.recMu.Unlock()
	}
}

// linkImported makes it (a meetings item, or nil) r's imported meeting, linked in Items.
func linkImported(r *Recording, it *Item) {
	if it == nil {
		return
	}
	r.ImportedMeeting = &MeetingRef{Kind: recordingwire.MeetingRefKind(it.Kind), ID: recordingwire.ItemID(it.ID), Name: oneLine(it.Title)}
	r.Items = addUnique(r.Items, it.Kind+"/"+it.ID)
}

// matchCalendar is the calendar item r overlaps: one starting at most recordingwire.CalendarAhead before r and before
// r ends (recordingwire.InMatchWindow), the closest start winning, an event (the scheduled one) before a meeting (the
// video call held). An app that lists a meeting once per join has the other joins folded into r's row by the Meetings
// list (the knowledge base's meetingFold), not linked here.
// matchCalendar is the calendar item r overlaps: one starting at most recordingwire.CalendarAhead before r and before
// r ends (recordingwire.InMatchWindow), the closest start winning, an event (the scheduled one) before a meeting (the
// video call held). The selection algorithm is minutesalgo.MatchCalendar; this maps the writers' Item values and the
// hub window bounds onto the extension's pure values.
func matchCalendar(r *Recording, kinds ...[]*Item) *Item {
	from, to, ok := recordingwire.MatchWindow(r)
	if !ok {
		return nil
	}
	window := minutesalgo.CalendarWindow{Start: r.StartedAt, From: from, To: to}
	extKinds := make([][]minutesalgo.CalendarItem, len(kinds))
	for i, items := range kinds {
		extKinds[i] = make([]minutesalgo.CalendarItem, len(items))
		for j, it := range items {
			extKinds[i][j] = minutesalgo.CalendarItem{At: it.At, Title: it.Title}
		}
	}
	ki, ii := minutesalgo.MatchCalendar(window, extKinds...)
	if ki < 0 {
		return nil
	}
	return kinds[ki][ii]
}

// minutesLine is a line as the model reads it: a transcript line, N what it cites, or a photo's (Photo its number, N
// 0), or a shared meeting artifact's (Artifact its number, N 0). End, Speaker, Unsure and UnreliableTiming are set for
// hub-transcribed meetings (#17674).
type minutesLine struct {
	N                int
	Photo            int
	Artifact         int
	At               float64
	End              float64
	Text             string
	Speaker          SpeakerID
	Unsure           bool
	Persona          bool
	UnreliableTiming bool
}

// minutesAnswer is the model's minutes (kb/minutes, kb/minutes_merge): items cite transcript lines, or photos, by
// number. The points and decisions come in topics (#6563), or outside them in the old shape; the summary card's
// headline, conclusions and a topic's title, group and icon are lenient (modelText, modelList): malformed, they are
// dropped rather than making the answer unusable.
type minutesAnswer struct {
	Title       string                      `json:"title"`
	Where       string                      `json:"where"`
	Attendees   []string                    `json:"attendees"`
	Headline    modelText                   `json:"headline"`
	Conclusions modelList[answerConclusion] `json:"conclusions"`
	Topics      answerTopics                `json:"topics"`
	Points      []answerPoint               `json:"points"`
	Decisions   []answerItem                `json:"decisions"`
	Actions     []answerAction              `json:"actions"`
	Open        []answerItem                `json:"open"`
	Debates     modelList[answerDebate]     `json:"debates"`
}

// answerPoint is a point of the model's answer, in a topic or (the old shape) outside topics.
type answerPoint struct {
	Text     string        `json:"text"`
	Line     modelLine     `json:"line"`
	Photo    modelPhoto    `json:"photo"`
	Artifact modelArtifact `json:"artifact"`
	Who      string        `json:"who"`
}

// answerItem is a decision or an open question of the model's answer.
type answerItem struct {
	Text     string        `json:"text"`
	Line     modelLine     `json:"line"`
	Photo    modelPhoto    `json:"photo"`
	Artifact modelArtifact `json:"artifact"`
}

// answerAction is an action item of the model's answer.
type answerAction struct {
	Who      string        `json:"who"`
	What     string        `json:"what"`
	By       string        `json:"by"`
	DueDate  string        `json:"due_date"`
	Line     modelLine     `json:"line"`
	Photo    modelPhoto    `json:"photo"`
	Artifact modelArtifact `json:"artifact"`
}

// modelLine is a cited line number as models write it: 12, "12", "[12]" or "L12"; anything else is 0 (no line).
type modelLine int

func (l *modelLine) UnmarshalJSON(data []byte) error {
	*l = modelLine(modelNumber(data, "[]#Ll "))
	return nil
}

// modelPhoto is a cited photo number as models write it: 3, "3", "P3" or "[P3]"; anything else is 0 (no photo).
type modelPhoto int

func (p *modelPhoto) UnmarshalJSON(data []byte) error {
	*p = modelPhoto(modelNumber(data, "[]#Pp "))
	return nil
}

// modelArtifact is a cited shared-material number as models write it: 1, "1", "M1", "[M1]" or "A1"; anything else is 0.
type modelArtifact struct{ n int }

func (a *modelArtifact) UnmarshalJSON(data []byte) error {
	a.n = modelNumber(data, "[]#MmAa ")
	return nil
}

// modelNumber is the positive whole number a model wrote as JSON data, a string's cut characters trimmed; 0 for
// anything else.
func modelNumber(data []byte, cut string) int {
	data = bytes.TrimSpace(data)
	text := string(data)
	if len(data) > 0 && data[0] == '"' {
		if json.Unmarshal(data, &text) != nil {
			return 0
		}
	}
	text = strings.Trim(strings.TrimSpace(text), cut)
	if f, err := strconv.ParseFloat(text, 64); err == nil && f == float64(int(f)) && f > 0 {
		return int(f)
	}
	return 0
}

// writeMinutes makes and stores the minutes of recording id from what is committed now: its transcript of record
// (in hub mode the hub's sentences, waiting for the final ones as long as transcriptionHolds).
func (e *engine) writeMinutes(ctx context.Context, id string) error {
	files, meeting, hub, err := e.Store.recordSnapshot(id)
	if err != nil {
		return err
	}
	if files["meta.json"] == nil {
		return nil // deleted
	}
	var r Recording
	if err := json.Unmarshal(files["meta.json"], &r); err != nil {
		return err
	}
	r.Conv = meeting
	now := e.now()
	if !r.Complete || r.Chars == 0 || r.MinutesState != MinutesPending || r.Trimmed() ||
		transcriptionHolds(&r, now) || speakersHolds(&r, now) {
		return nil
	}
	if meeting != nil && meeting.Speakers != nil && meeting.Speakers.State == SpeakerStateWaiting && transcriptionDone(&r) {
		updated, err := e.expireSpeakersWaiting(id, meeting.Speakers.Since, meeting.Speakers.Tries)
		if err != nil {
			return err
		}
		if updated != nil {
			meeting = updated
			r.Conv = meeting
			if speakersHolds(&r, e.now()) {
				return nil
			}
		}
	}
	var device []RecordingSegment
	if err := json.Unmarshal(files["segments.json"], &device); err != nil {
		return err
	}
	segs := e.Store.TranscriptOfRecord(hubMode(meeting), device, hub.Segments)
	// Minutes made from the final transcript take the hub's audio with them once written (storeMinutes).
	final := transcriptionDone(&r)
	zone := e.Store.Zone()
	var segLabels []recordingwire.AlignedSpeakerLine
	if r.HubTranscribed() && meeting != nil && meeting.Speakers != nil &&
		meeting.Speakers.State == SpeakerStateReady && meeting.Speakers.Quality == SpeakerQualityOk {
		if turns, err := e.Store.speakerTurns(id); err == nil && turns != nil {
			if aligned, err := e.Store.core.AlignTranscriptSpeakers(recordingwire.SpeakerAlignInput{
				Segments: segs,
				Turns:    turns.Turns,
				Covered:  turns.Covered,
				Speakers: *meeting.Speakers,
				Timing:   hub.EffectiveTiming(),
			}); err == nil {
				segLabels = aligned.Lines
			} else {
				e.logf("recording %s: align transcript speakers: %v", id, err)
			}
		}
	}
	timingSpread := hub.EffectiveTiming() == TimingSpread
	numbered := false
	lines := make([]minutesLine, 0, len(segs))
	for i, sg := range segs {
		if sg.Echo {
			continue // Persona's own answer, heard by the microphone: not the meeting's (N still counts it: citations index segs)
		}
		if t := strings.Join(strings.Fields(sg.Text), " "); t != "" {
			end := sg.End
			if end < sg.Start {
				end = sg.Start
			}
			ml := minutesLine{
				N:                i + 1,
				At:               sg.Start,
				End:              end,
				Text:             clip(t, minutesLineRunes),
				UnreliableTiming: r.HubTranscribed() && strings.EqualFold(sg.Source, SourceHub) && timingSpread,
			}
			if i < len(segLabels) && segLabels[i].Speaker != "" {
				ml.Speaker = segLabels[i].Speaker
				ml.Unsure = segLabels[i].Unsure
				numbered = true
			}
			lines = append(lines, ml)
		}
	}
	// Authoritative spoken utterances delivered by Persona in the meeting (from Timeline.Speaking):
	// interleaved by time and tagged 〔Persona〕 while ASR echo segments stay excluded above.
	personaSpans := personaSpokenSpans(meeting)
	for j, sp := range personaSpans {
		end := sp.End
		if end < sp.Start {
			end = sp.Start
		}
		lines = append(lines, minutesLine{
			N:       len(segs) + 1 + j,
			At:      sp.Start,
			End:     end,
			Text:    clip(sp.Text, minutesLineRunes),
			Persona: true,
		})
	}
	// The photos with words, among the lines in time order (after the lines of the same second). A photo added or
	// deleted from now on makes them again (photosRemake), and one deleted is cited by nothing stored
	// (storeMinutes).
	for _, p := range e.PhotoTexts(id) {
		if t := materialalgo.PhotoWords(materialalgo.PhotoText(p), true, prompts.ContextBody); t != "" {
			lines = append(lines, minutesLine{Photo: p.N, At: p.At, Text: t})
		}
	}
	// Shared meeting materials (magic-share documents, chat images/files/links), interleaved by time under an
	// aggregate content cap so large documents stay bounded while remaining citable.
	artBook, _ := e.Store.readArtifacts(id)
	artLines, materialsTruncated := e.minutesArtifactLines(artBook.Artifacts)
	lines = append(lines, artLines...)
	slices.SortStableFunc(lines, func(a, b minutesLine) int { return cmp.Compare(a.At, b.At) })
	chunks, partial := chunkLines(lines, cmp.Or(e.minutesCall, minutesOneCall), cmp.Or(e.minutesPart, minutesChunk), minutesMaxChunks)
	if len(chunks) == 0 {
		return nil
	}
	in := e.minutesInput(&r, zone)
	model := e.modelFor(PurposeMeetingMinutes)
	callTime := minutesCallTime(minutesTimeouts(&r))
	callMax := func(system, user string, maxTokens int, out *minutesAnswer) error {
		cctx, cancel := context.WithTimeout(ctx, callTime)
		defer cancel()
		return jsonMaxNoThinking(cctx, model, system, user, maxTokens, out)
	}
	call := func(system, user string, out *minutesAnswer) error { return callMax(system, user, minutesTokens, out) }
	lang := e.outputLang(&r)
	owner := e.writingOwner(lang)
	owner.Speakers = numbered
	owner.Artifacts = len(artBook.Artifacts) > 0
	owner.Online = r.Device == recordingwire.DeviceLark
	owner.PersonaSpoke = len(personaSpans) > 0
	system := prompts.RenderKBMinutes(owner)
	// withTail is c's answer ans, and when ans stops well before c's end (partTail) the answers for the rest of c,
	// asked for again as part of the same total: a model that stopped early must not take the rest of the meeting with
	// it (#28751). A rest whose answer can't be used leaves ans as it is; a rest that can't be had now (the round
	// stopped, the model paused or unreachable, out of time) leaves the minutes to a later round, as any part does.
	var collectChunk func(c []minutesLine, part, total, depth int) ([]partAnswer, error)
	withTail := func(c []minutesLine, ans minutesAnswer, part, total, depth int) ([]partAnswer, error) {
		tail := partTail(c, ans)
		if tail == nil || depth >= minutesMaxSplitDepth {
			return []partAnswer{{lines: c, ans: ans}}, nil
		}
		e.logf("recording %s: minutes: an answer cites nothing after %s; asking again for its last %d lines as part %d of %d",
			id, clockAt(r.StartedAt, tail[0].At, zone), len(tail), part, total)
		rest, err := collectChunk(tail, part, total, depth+1)
		switch {
		case err == nil:
			return append([]partAnswer{{lines: c[:len(c)-len(tail)], ans: ans}}, rest...), nil
		case unusableAnswer(err) && ctx.Err() == nil:
			e.logf("recording %s: minutes: part %d of %d, its last %d lines: %v", id, part, total, len(tail), err)
			return []partAnswer{{lines: c, ans: ans}}, nil
		}
		return nil, err
	}
	collectChunk = func(c []minutesLine, part, total, depth int) ([]partAnswer, error) {
		partIn := in
		partIn.Part, partIn.Parts, partIn.Transcript = part, total, renderMinutesLines(c, r.StartedAt, zone)
		var notes minutesAnswer
		err := call(system, prompts.RenderKBMinutesInput(partIn), &notes)
		if err == nil {
			return withTail(c, notes, part, total, depth)
		}
		if errors.Is(err, ai.ErrTruncated) && len(c) >= 2 && depth < minutesMaxSplitDepth {
			e.logf("recording %s: minutes: part %d of %d truncated; splitting %d lines into halves (depth %d)",
				id, part, total, len(c), depth+1)
			mid := len(c) / 2
			left, lerr := collectChunk(c[:mid], part, total, depth+1)
			if lerr != nil {
				return nil, lerr
			}
			right, rerr := collectChunk(c[mid:], part, total, depth+1)
			if rerr != nil {
				return nil, rerr
			}
			return append(left, right...), nil
		}
		return nil, err
	}
	mergeParts := func(collected []partAnswer) (minutesAnswer, []minutesLine, error) {
		buildMerge := func(each int) (prompts.KBMinutesMergeInput, []minutesLine) {
			merge := prompts.KBMinutesMergeInput{Meeting: in}
			merge.Meeting.Transcript = ""
			var allRead []minutesLine
			debateLimit := max(2, minutesMergeDebateTotal/len(collected))
			for idx, ca := range collected {
				allRead = append(allRead, ca.lines...)
				part := notesForMerge(idx+1, ca.ans, ca.lines, r.StartedAt, zone, each)
				if len(part.Debates) > debateLimit {
					part.Debates = part.Debates[:debateLimit]
				}
				merge.Parts = append(merge.Parts, part)
			}
			return merge, notedLines(allRead, merge.Parts)
		}
		each := max(2, minutesMergeItems/len(collected))
		merge, mergedRead := buildMerge(each)
		var merged minutesAnswer
		err := callMax(prompts.RenderKBMinutesMerge(owner), prompts.RenderKBMinutesMergeInput(merge), minutesMergeTokens, &merged)
		if errors.Is(err, ai.ErrTruncated) && each > 2 {
			smaller := max(2, each/2)
			e.logf("recording %s: minutes: merge of %d parts truncated; retrying with %d items/part", id, len(collected), smaller)
			merge, mergedRead = buildMerge(smaller)
			merged = minutesAnswer{}
			err = callMax(prompts.RenderKBMinutesMerge(owner), prompts.RenderKBMinutesMergeInput(merge), minutesMergeTokens, &merged)
		}
		// An answer that cites none of the notes is no merge (an empty or unrelated one): unusable, not a start to fill
		// in from the parts.
		if err == nil {
			if at, _ := timesOf(mergedRead).cited(merged); len(at) == 0 {
				err = errMinutesUnusable
			}
		}
		// An answer too long for its output even with fewer notes would be as long at the next try, and another
		// unusable one now would leave the minutes failed: the parts' own answers are the minutes rather than none
		// (#28751). Any other unusable answer is tried again at the next round, as before.
		lastTry := r.MinutesFailRev == r.Revision && r.MinutesFails+1 >= minutesTries
		if err != nil && (errors.Is(err, ai.ErrTruncated) || lastTry && unusableAnswer(err)) {
			e.logf("recording %s: minutes: merging %d parts: %v; the parts' own notes are the minutes", id, len(collected), err)
			merged, mergedRead = joinParts(collected)
			return merged, mergedRead, nil
		}
		if err != nil {
			return minutesAnswer{}, nil, fmt.Errorf("merging %d parts: %w", len(collected), err)
		}
		// The merged answer is all the minutes keep: what the parts noted of a stretch it says nothing of is kept from
		// the parts (#28751).
		merged, mergedRead, gaps := coverParts(merged, mergedRead, collected)
		if len(gaps) > 0 {
			e.logf("recording %s: minutes: the merge of %d parts left out what the parts noted at %s; kept the parts' items there",
				id, len(collected), gapsText(gaps, r.StartedAt, zone))
		}
		return merged, mergedRead, nil
	}
	var read []minutesLine
	var ans minutesAnswer
	if len(chunks) == 1 {
		read = chunks[0]
		singleIn := in
		singleIn.Part, singleIn.Parts, singleIn.Transcript = 1, 1, renderMinutesLines(chunks[0], r.StartedAt, zone)
		err := call(system, prompts.RenderKBMinutesInput(singleIn), &ans)
		if err == nil {
			// An answer that stops well before the end: the rest asked for as part 2 of 2, then both merged as a long
			// meeting's parts are (an unusable merge counted, one that can't be had now left to a later round).
			var got []partAnswer
			if got, err = withTail(chunks[0], ans, 2, 2, 1); err == nil && len(got) > 1 {
				ans, read, err = mergeParts(got)
			}
		} else if errors.Is(err, ai.ErrTruncated) && len(chunks[0]) >= 2 {
			e.logf("recording %s: minutes: single call truncated; splitting %d lines into halves", id, len(chunks[0]))
			mid := len(chunks[0]) / 2
			left, lerr := collectChunk(chunks[0][:mid], 1, 2, 1)
			if lerr != nil {
				return fmt.Errorf("part 1 of 2: %w", lerr)
			}
			right, rerr := collectChunk(chunks[0][mid:], 2, 2, 1)
			if rerr != nil {
				return fmt.Errorf("part 2 of 2: %w", rerr)
			}
			ans, read, err = mergeParts(append(left, right...))
		}
		if err != nil {
			return err
		}
	} else {
		var collected []partAnswer
		for i, c := range chunks {
			got, err := collectChunk(c, i+1, len(chunks), 0)
			if err != nil {
				return fmt.Errorf("part %d of %d: %w", i+1, len(chunks), err)
			}
			collected = append(collected, got...)
		}
		var err error
		ans, read, err = mergeParts(collected)
		if err != nil {
			return err
		}
	}
	m, err := e.buildMinutesWith(&r, ans, read, zone, lang, numbered)
	if err != nil {
		return err
	}
	m.References = buildMinutesReferences(artBook.Artifacts, minutesArtifacts(m))
	m.Partial = partial
	m.MaterialsTruncated = materialsTruncated
	return e.storeMinutes(ctx, &r, m, final)
}

// minutesArtifactLines prepares shared meeting materials for the minutes prompt under an aggregate content cap
// (minutesArtifactTotalRunes) in addition to the per-artifact cap (MinutesArtifactRunes). Every artifact keeps its
// metadata so it stays citable; truncated is true whenever any artifact's content was trimmed.
func (e *engine) minutesArtifactLines(artifacts []storedArtifact) (lines []minutesLine, truncated bool) {
	remaining := minutesArtifactTotalRunes
	for _, a := range artifacts {
		w := a.Words()
		if trimmed := strings.Join(strings.Fields(w.Content), " "); trimmed != "" {
			limit := min(recordingwire.MinutesArtifactRunes, remaining)
			n := len([]rune(trimmed))
			if n > limit {
				truncated = true
				if limit > 0 {
					w.Content = clipRunes(trimmed, limit)
					remaining -= limit
				} else {
					w.Content = ""
				}
			} else {
				w.Content = trimmed
				remaining -= n
			}
		}
		if t := materialalgo.ArtifactWords(toMaterialArtifactText(w), true, prompts.ContextBody); t != "" {
			lines = append(lines, minutesLine{Artifact: a.N, At: a.At, Text: t})
		}
	}
	return lines, truncated
}

// minutesInput is what the model is told about recording r besides its transcript.
func (e *engine) minutesInput(r *Recording, zone *time.Location) prompts.KBMinutesInput {
	in := prompts.KBMinutesInput{Pinned: r.Pinned, Title: cmp.Or(r.Title, calendarTitle(r)), Start: r.StartedAt.In(zone),
		End: recordingEnd(r).In(zone), Weekday: weekdayZH[r.StartedAt.In(zone).Weekday()], Minutes: int(r.Duration / 60),
		Language: r.Language}
	if r.Meeting != nil {
		in.Meeting = r.Meeting.Name
	}
	if c := r.Calendar; c != nil {
		in.Attendees, in.Location = c.Attendees, c.Location
	}
	if people, joined := minutesPeople(r); joined {
		in.Participants, in.Attendees = people, nil
	}
	return in
}

// minutesPeople is who attended r: the people the meeting platform says joined when it named them (#28751), else the
// calendar's attendees; joined says which.
// minutesPeople is who attended r: the people the meeting platform says joined when it named them (#28751), else the
// calendar's. The selection is minutesalgo.MinutesPeople.
func minutesPeople(r *Recording) (people []string, joined bool) {
	in := minutesalgo.PeopleInput{}
	if r.Conv != nil && r.Conv.Capture != nil {
		in.CaptureParticipants = r.Conv.Capture.Participants
	}
	if r.Calendar != nil {
		in.HasCalendar = true
		in.CalendarAttendees = r.Calendar.Attendees
	}
	return minutesalgo.MinutesPeople(in)
}

var weekdayZH = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// untitledMinutes is the title of r's minutes in lang when neither the user, the calendar nor the model gives one: r's
// summary's title, else when it started, said in lang (kb-minutes.untitled). Chinese minutes take r's name in lists,
// which says the same (Store.recordingName).
func untitledMinutes(r *Recording, zone *time.Location, lang i18n.Lang) string {
	switch {
	case lang == i18n.ZhHans:
		return r.Name
	case r.AITitle != "":
		return r.AITitle
	}
	return i18n.T(lang, "kb-minutes.untitled", i18n.Args{"when": r.StartLabel(zone)})
}

// minutesLineWeight is the rune budget of l for chunkLines, including the optional 〔S…〕 speaker marker (#17674).
// The rule is minutesalgo.LineWeight.
func minutesLineWeight(l minutesLine) int { return minutesalgo.LineWeight(toExtLine(l)) }

// chunkLines cuts lines into chunks of about size runes at line boundaries: one chunk when all of them fit in one,
// at most max chunks (partial: lines were left out). The algorithm is minutesalgo.ChunkLines.
func chunkLines(lines []minutesLine, one, size, max int) (chunks [][]minutesLine, partial bool) {
	extChunks, partial := minutesalgo.ChunkLines(toExtLines(lines), one, size, max)
	if extChunks == nil {
		return nil, partial
	}
	out := make([][]minutesLine, len(extChunks))
	for i, c := range extChunks {
		out[i] = fromExtLines(c)
	}
	return out, partial
}

// renderMinutesLines is the transcript as the model reads it: "[N] HH:MM:SS text" per line (or "[N] HH:MM:SS 〔S2〕 text"
// when a speaker label is present) in the user's zone, a photo's line as photos.md has it (photoLine). The rendering is
// minutesalgo.RenderMinutesLines.
func renderMinutesLines(lines []minutesLine, start time.Time, zone *time.Location) string {
	return minutesalgo.RenderMinutesLines(toExtLines(lines), start, zone)
}

// notesForMerge is a chunk's notes for the merging call, keeping only items citing a line or a photo of that chunk,
// each without the model's marks (the merging call marks them again) and clipped to minutesNoteRunes. The pure
// algorithm is minutesalgo.NotesForMerge; this maps the strong contract part onto the prompt wire shape.
func notesForMerge(part int, a minutesAnswer, chunk []minutesLine, start time.Time, zone *time.Location, each int) prompts.KBMinutesPart {
	return fromExtMergePart(minutesalgo.NotesForMerge(part, toExtAnswer(a), toExtLines(chunk), start, zone, each))
}

func fromExtMergePart(p minutesalgo.MergePart) prompts.KBMinutesPart {
	out := prompts.KBMinutesPart{
		Part: p.Part, From: p.From, To: p.To, Where: p.Where, Attendees: p.Attendees,
		Points: fromExtMergeNotes(p.Points), Decisions: fromExtMergeNotes(p.Decisions),
		Actions: fromExtMergeNotes(p.Actions), Open: fromExtMergeNotes(p.Open),
		Debates: fromExtMergeDebates(p.Debates),
	}
	return out
}

func fromExtMergeNotes(in []minutesalgo.MergeNote) []prompts.KBMinutesNote {
	if in == nil {
		return nil
	}
	out := make([]prompts.KBMinutesNote, len(in))
	for i, n := range in {
		out[i] = prompts.KBMinutesNote{
			Line: n.Line, Photo: n.Photo, Artifact: n.Artifact, Text: n.Text, Who: n.Who,
			By: n.By, DueDate: n.DueDate, Topic: n.Topic, Speaker: n.Speaker,
		}
	}
	return out
}

// notedLines is the lines, photos and artifacts of read the parts' notes cite.
// The citation collection is minutesalgo.NotedLines; this maps the prompt parts
// onto the extension's citation-only shape.
func notedLines(read []minutesLine, parts []prompts.KBMinutesPart) []minutesLine {
	extParts := make([]minutesalgo.NotedPart, len(parts))
	for i, p := range parts {
		ep := minutesalgo.NotedPart{
			Points:    toExtNotedCitations(p.Points),
			Decisions: toExtNotedCitations(p.Decisions),
			Actions:   toExtNotedCitations(p.Actions),
			Open:      toExtNotedCitations(p.Open),
		}
		if p.Debates != nil {
			ep.Debates = make([]minutesalgo.NotedDebate, len(p.Debates))
			for j, d := range p.Debates {
				ed := minutesalgo.NotedDebate{OutcomeLine: d.OutcomeLine}
				if d.Positions != nil {
					ed.Positions = make([]minutesalgo.NotedPosition, len(d.Positions))
					for k, pos := range d.Positions {
						epos := minutesalgo.NotedPosition{Line: pos.Line}
						if pos.Also != nil {
							epos.Also = make([]minutesalgo.NotedAlso, len(pos.Also))
							for a, al := range pos.Also {
								epos.Also[a] = minutesalgo.NotedAlso{Line: al.Line}
							}
						}
						ed.Positions[k] = epos
					}
				}
				ep.Debates[j] = ed
			}
		}
		extParts[i] = ep
	}
	return fromExtLines(minutesalgo.NotedLines(toExtLines(read), extParts))
}

func toExtNotedCitations(in []prompts.KBMinutesNote) []minutesalgo.NotedCitation {
	if in == nil {
		return nil
	}
	out := make([]minutesalgo.NotedCitation, len(in))
	for i, n := range in {
		out[i] = minutesalgo.NotedCitation{Line: n.Line, Photo: n.Photo, Artifact: n.Artifact}
	}
	return out
}

func firstN[T any](s []T, n int) []T { return minutesalgo.FirstN(s, n) }

// buildMinutes checks the model's answer against the lines it read: every item must cite one of them (a transcript
// line, or a photo: its time then), a person must be named in them or in the calendar, a due date must be a real day
// from the meeting on (within a year). A photo's words count as said. The minutes are in lang.
func (e *engine) buildMinutes(r *Recording, a minutesAnswer, read []minutesLine, zone *time.Location, lang i18n.Lang) (*Minutes, error) {
	return e.buildMinutesWith(r, a, read, zone, lang, false)
}

func (e *engine) buildMinutesWith(r *Recording, a minutesAnswer, read []minutesLine, zone *time.Location, lang i18n.Lang, numbered bool) (*Minutes, error) {
	people, joined := minutesPeople(r)
	in := minutesalgo.BuildInput{
		Answer:         toExtAnswer(a),
		Read:           toExtLines(read),
		Zone:           zone,
		Language:       string(lang),
		Numbered:       numbered,
		RecordingTitle: r.Title,
		CalendarTitle:  calendarTitle(r),
		UntitledTitle:  untitledMinutes(r, zone, lang),
		ModelTitle:     titleLine(a.Title),
		When:           minutesWhen(r, zone),
		Day:            cmp.Or(r.DateOnly(), r.StartedAt.In(zone).Format(time.DateOnly)),
		People:         people,
		Joined:         joined,
		StoreSpan:      r.HubTranscribed() && (r.Conv == nil || r.Conv.Speakers == nil || r.Conv.Speakers.State != SpeakerStateCleared),
	}
	in.Start, in.End = minutesSpan(r, zone)
	if r.Calendar != nil {
		in.CalendarLocation = r.Calendar.Location
		in.CalendarAttendees = r.Calendar.Attendees
	}
	built, why, err := minutesalgo.BuildMinutes(in)
	if err != nil {
		if errors.Is(err, minutesalgo.ErrMinutesUnusable) {
			return nil, errMinutesUnusable
		}
		return nil, err
	}
	if why != "" {
		e.logf("recording %s: minutes: no overview: %s", r.ID, why)
	}
	return fromExtMinutes(built), nil
}

// fromExtMinutes maps the pure built minutes onto the stored recordingwire shape.
func fromExtMinutes(m *minutesalgo.Minutes) *Minutes {
	if m == nil {
		return nil
	}
	out := &Minutes{
		Title:      m.Title,
		When:       m.When,
		Where:      m.Where,
		Attendees:  m.Attendees,
		Language:   m.Language,
		ModelTitle: m.ModelTitle,
		Start:      m.Start,
		End:        m.End,
		Overview:   fromExtOverview(m.Overview),
		Debates:    fromExtStoredDebates(m.Debates),
	}
	for _, p := range m.Points {
		out.Points = append(out.Points, MinutesPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, x := range m.Decisions {
		out.Decisions = append(out.Decisions, MinutesPoint(x))
	}
	for _, x := range m.Actions {
		out.Actions = append(out.Actions, MinutesAction{ID: string(x.ID), Who: x.Who, What: x.What, By: x.By, DueDate: x.DueDate, At: x.At, Photo: x.Photo, Artifact: x.Artifact})
	}
	for _, x := range m.Open {
		out.Open = append(out.Open, MinutesItem{Text: x.Text, At: x.At, Photo: x.Photo, Artifact: x.Artifact})
	}
	return out
}

// toExtMinutesForRender maps the stored minutes onto the pure render shape,
// including the host-filled references and truncation flags.
func toExtMinutesForRender(m *Minutes) *minutesalgo.Minutes {
	out := &minutesalgo.Minutes{
		Title:              m.Title,
		When:               m.When,
		Where:              m.Where,
		Attendees:          m.Attendees,
		Language:           m.Language,
		ModelTitle:         m.ModelTitle,
		Start:              m.Start,
		End:                m.End,
		Overview:           toExtOverview(m.Overview),
		Debates:            toExtStoredDebates(m.Debates),
		Partial:            m.Partial,
		MaterialsTruncated: m.MaterialsTruncated,
		Markdown:           m.Markdown,
	}
	for _, p := range m.Points {
		out.Points = append(out.Points, minutesalgo.BuiltPoint{Text: p.Text, At: p.At, Photo: p.Photo, Artifact: p.Artifact, Who: p.Who})
	}
	for _, x := range m.Decisions {
		out.Decisions = append(out.Decisions, minutesalgo.BuiltPoint(x))
	}
	for _, x := range m.Actions {
		out.Actions = append(out.Actions, minutesalgo.BuiltAction{ID: minutesalgo.ActionID(x.ID), Who: x.Who, What: x.What, By: x.By, DueDate: x.DueDate, At: x.At, Photo: x.Photo, Artifact: x.Artifact})
	}
	for _, x := range m.Open {
		out.Open = append(out.Open, minutesalgo.BuiltItem{Text: x.Text, At: x.At, Photo: x.Photo, Artifact: x.Artifact})
	}
	for _, r := range m.References {
		out.References = append(out.References, minutesalgo.MinutesReference{
			N:                r.N,
			Kind:             minutesalgo.ArtifactKind(r.Kind),
			Title:            r.Title,
			URL:              r.URL,
			Sharer:           r.Sharer,
			At:               r.At,
			Cited:            r.Cited,
			HasImage:         r.HasImage,
			UnreadableReason: r.UnreadableReason,
		})
	}
	return out
}

// buildMinutesReferences lists the shared materials of artifacts in stored order, marking each Cited when its number
// is in cited. The pure rule is minutesalgo.BuildReferences; this maps the stored artifacts onto its source shape.
func buildMinutesReferences(artifacts []storedArtifact, cited map[int]bool) []MinutesReference {
	src := make([]minutesalgo.ReferenceSource, len(artifacts))
	for i, a := range artifacts {
		src[i] = minutesalgo.ReferenceSource{
			N: a.N, Kind: minutesalgo.ArtifactKind(a.Kind), Title: a.Title, URL: a.URL, Sharer: a.Sharer, At: a.At,
			HasImage: a.HasImage, UnreadableReason: a.UnreadableReason,
		}
	}
	ext := minutesalgo.BuildReferences(src, cited)
	if ext == nil {
		return nil
	}
	out := make([]MinutesReference, len(ext))
	for i, r := range ext {
		out[i] = MinutesReference{
			N: r.N, Kind: recordingwire.ArtifactKind(r.Kind), Title: r.Title, URL: r.URL, Sharer: r.Sharer, At: r.At,
			Cited: r.Cited, HasImage: r.HasImage, UnreadableReason: r.UnreadableReason,
		}
	}
	return out
}

// capItems is at most minutesMaxItems of s (in time order), spread over the whole meeting rather than its first ones.
func capItems[T any](s []T) []T { return spreadN(s, minutesMaxItems) }

// dueDate is s when it is a YYYY-MM-DD day from day (the meeting's, YYYY-MM-DD) to a year after it, else "". The rule
// is minutesalgo.DueDate.
func dueDate(s string, day string) string { return minutesalgo.DueDate(s, day) }

// spoken reports whether name is said in text; the whole-word rule for Latin names is minutesalgo.Spoken.
func spoken(text, name string) bool { return minutesalgo.Spoken(text, name) }

// wordByte reports whether text[i] is an ASCII letter or digit (false outside text).
func wordByte(text string, i int) bool { return minutesalgo.WordByte(text, i) }

// minutesWhen is "2006-01-02 15:04–16:10" in the user's zone; the formatting is minutesalgo.MinutesWhen.
func minutesWhen(r *Recording, zone *time.Location) string {
	if date := r.DateOnly(); date != "" {
		return date
	}
	return minutesalgo.MinutesWhen(r.StartedAt, recordingEnd(r), zone)
}

// keepTodos carries the to-dos made of the previous minutes' actions over to the same task for the same person in m.
// The matching is minutesalgo.KeepTodos; this maps the writers' action fields and writes the carried ids back.
func keepTodos(m, old *Minutes) {
	newActions := make([]minutesalgo.TodoAction, len(m.Actions))
	for i, a := range m.Actions {
		newActions[i] = minutesalgo.TodoAction{Who: a.Who, What: a.What, TodoID: minutesalgo.TodoID(a.TodoID)}
	}
	oldActions := make([]minutesalgo.TodoAction, len(old.Actions))
	for i, a := range old.Actions {
		oldActions[i] = minutesalgo.TodoAction{Who: a.Who, What: a.What, TodoID: minutesalgo.TodoID(a.TodoID)}
	}
	minutesalgo.KeepTodos(newActions, oldActions)
	for i := range m.Actions {
		m.Actions[i].TodoID = string(newActions[i].TodoID)
	}
}

// renderMinutes is minutes.md: the minutes with clock times, sections without anything left out; an item citing a
// photo ends with its number. Its headings and fixed words are in the minutes' language (kb-minutes.json). Minutes
// with an overview follow it (renderOverview).
func renderMinutes(m *Minutes, start time.Time, zone *time.Location) string {
	return renderMinutesWith(m, start, zone, nil)
}

func (e *engine) renderMinutes(m *Minutes, start time.Time, zone *time.Location, speakers *MeetingSpeakers) string {
	return renderMinutesWith(m, start, zone, e.debateWhoFunc(speakers))
}

func renderMinutesWith(m *Minutes, start time.Time, zone *time.Location, debateWho func(MinutesDebatePosition, i18n.Lang, func(string) string) string) string {
	if m.Overview != nil {
		return renderOverviewWith(m, start, zone, debateWho)
	}
	opts := minutesRenderOptions(m, start, zone, func(s string) string { return s }, debateWho)
	return minutesalgo.RenderMinutes(toExtMinutesForRender(m), opts)
}

// renderOverview is minutes.md of minutes with an overview (docs/assistant/meeting-minutes.md "Markdown"): the
// headline, the core conclusions, any disagreements, then each group's topics (a topic a ## heading with one group, a
// ### under its group's ## with several), each decision after "Decided:", then the action items and open questions as
// without one, any referenced materials, and the AI note last. A literal * is escaped, and the bold places are wrapped in **.
func renderOverview(m *Minutes, start time.Time, zone *time.Location) string {
	return renderOverviewWith(m, start, zone, nil)
}

func renderOverviewWith(m *Minutes, start time.Time, zone *time.Location, debateWho func(MinutesDebatePosition, i18n.Lang, func(string) string) string) string {
	opts := minutesRenderOptions(m, start, zone, escapeStars, debateWho)
	return minutesalgo.RenderOverview(toExtMinutesForRender(m), opts)
}

// minutesRenderOptions resolves every kb-minutes word and parameterized sentence the pure Markdown renderers need.
// The dynamic arguments arrive already escaped by the layout's esc at the same sites the old builder escaped them;
// the debate section's labels and Core speaker resolver are built by minutesDebateOptions.
func minutesRenderOptions(m *Minutes, start time.Time, zone *time.Location, esc func(string) string, debateWho func(MinutesDebatePosition, i18n.Lang, func(string) string) string) minutesalgo.RenderOptions {
	l := storedLang(m.Language)
	clock := func(sec float64) string { return "[" + clockAt(start, sec, zone) + "] " }
	labels := minutesalgo.RenderLabels{
		Points:             i18n.T(l, "kb-minutes.points"),
		Decisions:          i18n.T(l, "kb-minutes.decisions"),
		Actions:            i18n.T(l, "kb-minutes.actions"),
		Open:               i18n.T(l, "kb-minutes.open"),
		Conclusions:        i18n.T(l, "kb-minutes.conclusions"),
		Decided:            i18n.T(l, "kb-minutes.decided"),
		References:         i18n.T(l, "kb-minutes.references"),
		AINote:             i18n.T(l, "kb-minutes.ai_note"),
		Partial:            i18n.T(l, "kb-minutes.partial"),
		MaterialsTruncated: i18n.T(l, "kb-minutes.materials_truncated"),
		ListSep:            i18n.T(l, "kb-minutes.list_sep"),
		Who:                func(who string) string { return i18n.T(l, "kb-minutes.who", i18n.Args{"who": who}) },
		When:               func(when string) string { return i18n.T(l, "kb-minutes.when", i18n.Args{"when": when}) },
		Where:              func(where string) string { return i18n.T(l, "kb-minutes.where", i18n.Args{"where": where}) },
		Attendees:          func(names string) string { return i18n.T(l, "kb-minutes.attendees", i18n.Args{"names": names}) },
		Owner:              func(who string) string { return i18n.T(l, "kb-minutes.owner", i18n.Args{"who": who}) },
		By:                 func(by string) string { return i18n.T(l, "kb-minutes.by", i18n.Args{"by": by}) },
		Photo:              func(n int) string { return i18n.T(l, "kb-minutes.photo", i18n.Args{"n": n}) },
		Material:           func(n int) string { return i18n.T(l, "kb-minutes.material", i18n.Args{"n": n}) },
		MaterialNamed: func(n int, title string) string {
			return i18n.T(l, "kb-minutes.material_named", i18n.Args{"n": n, "title": title})
		},
		MaterialUnreadable: func(reason string) string {
			return i18n.T(l, "kb-minutes.material_unreadable", i18n.Args{"reason": reason})
		},
	}
	return minutesalgo.RenderOptions{
		Labels: labels,
		Clock:  clock,
		Escape: esc,
		Debate: minutesDebateOptions(l, clock, esc, debateWho),
	}
}

// escapeMarkdownLinkText escapes the square brackets of a link's text so a material title cannot break the link.
// The rule is minutesalgo.EscapeMarkdownLinkText.
func escapeMarkdownLinkText(s string) string { return minutesalgo.EscapeMarkdownLinkText(s) }

// storeMinutes writes m for snapshot r (the revision read) unless the recording was deleted or trimmed meanwhile, then
// tells MinutesWritten once they are the current revision's, unless they were made again only for a photo or the final
// transcript (quietMinutes). Items citing a photo no longer listed are left out; when the photos the minutes cite
// changed, so does PartPhotos, before the minutes are written. final: they were made from a hub-mode recording's final
// transcript, so its audio goes once they are stored and nothing asked for them again meanwhile (quiet or not).
func (e *engine) storeMinutes(ctx context.Context, r *Recording, m *Minutes, final bool) error {
	st := e.Store
	st.recMu.Lock()
	cur, ok := st.Recording(string(r.ID))
	if !ok || cur.Trimmed() {
		// Trimmed while the model wrote them: the minutes the trim kept (and the photos they cite) stay as they are.
		st.recMu.Unlock()
		return nil
	}
	book, err := st.readPhotos(string(cur.ID))
	if err != nil {
		st.recMu.Unlock()
		return err
	}
	artBook, _ := st.readArtifacts(string(cur.ID))
	// A photo deleted while the model wrote them is cited by nothing stored (and they are made again: photoDelete).
	dropUnlistedPhotos(m, book)
	// The version after both meta's and the file's: a write of minutes.json that meta.json never caught up with (a
	// crash between the two) must not give different actions the version an app may still confirm.
	m.Version, m.Revision, m.GeneratedAt = cur.MinutesVersion+1, r.Revision, e.now().UTC()
	var before, beforeArts map[int]bool
	if old, err := st.ReadMinutes(string(cur.ID)); err == nil {
		m.Version = max(m.Version, old.Version+1)
		keepTodos(m, old)
		before = minutesPhotos(old)
		beforeArts = minutesArtifacts(old)
	}
	// Each photo's cited follows the minutes: PartPhotos' revision moves first, so that a failure leaves the minutes
	// pending (made again at the next round) and a crash between costs only a revision too many.
	photos := citedChanged(book, before, minutesPhotos(m))
	if photos {
		if err := st.bumpPhotosRev(string(cur.ID), cur.StartedAt); err != nil {
			st.recMu.Unlock()
			return fmt.Errorf("photos before the minutes: %w", err)
		}
	}
	artifacts := artifactCitedChanged(artBook, beforeArts, minutesArtifacts(m))
	if artifacts {
		if err := st.bumpArtifactsRev(string(cur.ID), cur.StartedAt); err != nil {
			st.recMu.Unlock()
			return fmt.Errorf("artifacts before the minutes: %w", err)
		}
	}
	// Attribute disagreement positions and render Markdown under recMu -> meetMu -> recFilesMu against the latest
	// speaker roster and timeline, so edits or a late timeline arriving during generation are never overwritten.
	wrote, err := func() (bool, error) {
		st.meetMu.Lock()
		defer st.meetMu.Unlock()
		st.recFilesMu.Lock()
		defer st.recFilesMu.Unlock()
		meeting, _ := st.readMeeting(string(cur.ID))
		speakers := recordingwire.MeetingSpeakersOf(meeting)
		if cur.HubTranscribed() && speakers != nil && speakers.State == SpeakerStateReady {
			turns, _ := st.readSpeakerTurnsLocked(string(cur.ID))
			hub, _ := st.readHubLocked(string(cur.ID))
			e.attributeDebates(m, speakers, turns, hub.EffectiveTiming(), false)
		} else if speakers != nil && speakers.State == SpeakerStateCleared {
			clearDebateSpeakerData(m)
		} else {
			clearDebateAttribution(m)
		}
		m.Markdown = e.renderMinutes(m, r.StartedAt, st.Zone(), speakers)
		return st.putMinutesLocked(string(cur.ID), m)
	}()
	if err != nil || !wrote {
		st.recMu.Unlock()
		return err
	}
	quiet := quietMinutes(cur)
	cur.MinutesVersion = m.Version
	if m.GeneratedAt.After(cur.Updated) {
		cur.Updated = m.GeneratedAt
	}
	if m.ModelTitle != "" { // the minutes' title is the recording's from now on, unless someone named it (NameSource)
		cur.AITitle, cur.AITitleFrom = m.ModelTitle, AITitleMinutes
		cur.Name = e.recordingName(cur)
	}
	clearMinutesFailures(cur)
	if cur.MinutesAsks == r.MinutesAsks { // else asked again meanwhile (the user, a photo): made again at the next round
		cur.MinutesRev = r.Revision
	}
	planMinutes(cur)
	ready := cur.MinutesState == MinutesReady
	if ready {
		cur.MinutesQuiet = 0 // settled: minutes of a later revision or request are pushed again
	}
	drop := final && cur.MinutesAsks == r.MinutesAsks
	err = st.putEntity(KindRecording, string(cur.ID), cur, &cur.Tagging, false)
	st.notify(KindRecording, string(cur.ID), "summary")
	if err == nil && m.ModelTitle != "" {
		st.notify(KindRecording, string(cur.ID), "metadata")
		e.index(KindRecording, string(cur.ID), cur.Name, cur.Tagging, cur.OneLine, cur.StartedAt)
	}
	snap := *cur
	st.recMu.Unlock()
	var changedParts []string
	if photos {
		changedParts = append(changedParts, PartPhotos)
	}
	if artifacts {
		changedParts = append(changedParts, PartArtifacts)
	}
	if len(changedParts) > 0 {
		e.meetingChanged(string(cur.ID), changedParts)
	}
	if err != nil {
		return err
	}
	e.dropAudioAfterMinutes(string(cur.ID), drop)
	if ready && !quiet && e.MinutesWritten != nil {
		e.MinutesWritten(ctx, snap, *m)
	}
	return nil
}
