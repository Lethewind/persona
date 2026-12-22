package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	recapalgo "github.com/nwverse/persona/server/extensions/recording/recapalgo"
	swprompt "github.com/nwverse/persona/server/extensions/recording/summarywriter/prompts"
)

// DayRecapResult reports one generated recap.
type dayRecapResult struct {
	ID      kbdoc.DomainID
	Version int
	Final   bool
	Recap   *recapDoc
}

// DayRecapResult is the exported alias of the unexported result record.
type DayRecapResult = dayRecapResult

// MeetingLister supplies the day's known meetings (meeting recordings and
// calendar items) for the merge prompt and the build's meeting matching. It is
// optional; production wires the host calendar/recording lookup.
type MeetingLister func(ctx context.Context, m *Meta, zone *time.Location) ([]recapalgo.Meeting, error)

// WithMeetingLister installs the known-meeting source for day recaps.
func WithMeetingLister(f MeetingLister) Option {
	return func(s *Service) { s.meetings = f }
}

// WithPushChannels sets the destination channels a recap is delivered to
// (for example ["push", "room"]). Delivery receipts dedupe against them.
func WithPushChannels(channels ...string) Option {
	return func(s *Service) { s.pushChannels = channels }
}

// WriteDayRecaps generates recaps for due day recordings and advances any due
// push retries. It returns the number of recaps written.
func (s *Service) WriteDayRecaps(ctx context.Context, max int) (int, error) {
	if max <= 0 {
		max = 10
	}
	if _, err := s.PushDayRecaps(ctx, max); err != nil {
		return 0, err
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	now := s.clock()
	var todo []dueItem
	for _, id := range ids {
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return 0, err
		}
		if !exists || m.Kind != KindDay || m.Trimmed() {
			continue
		}
		if m.RecapDue != nil && m.RecapDue.Base == m.Base &&
			(recapTargetFailed(m.RecapDue) || recapWaiting(m.RecapDue, now)) {
			continue
		}
		due := m.RecapDue != nil && !recapTargetFailed(m.RecapDue) && !recapWaiting(m.RecapDue, now)
		if due || (m.Chars > 0 && m.RecapNotedText < m.TextRev) {
			todo = append(todo, dueItem{id, m})
		}
	}
	sort.SliceStable(todo, func(i, j int) bool {
		if (todo[i].m.RecapDue != nil) != (todo[j].m.RecapDue != nil) {
			return todo[i].m.RecapDue != nil
		}
		return todo[i].m.StartedAt.After(todo[j].m.StartedAt)
	})
	n := 0
	for _, d := range todo {
		if n >= max || ctx.Err() != nil {
			break
		}
		if _, err := s.runDayRecap(ctx, d.id); err != nil {
			if isModelOutage(err) {
				return n, nil
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// AskDayRecap arms and immediately writes a day recap (manual ask). Silent
// keeps a historical refresh from arming a push; it never downgrades a
// non-silent due.
func (s *Service) AskDayRecap(ctx context.Context, id string, silent bool) (*DayRecapResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	now := s.clock()
	if _, err := s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if cur.Trimmed() {
			return kbdoc.Commit{}, ErrTranscriptExpired
		}
		if cur.Kind != KindDay {
			return kbdoc.Commit{}, errors.New("not an all-day recording")
		}
		if cur.Chars == 0 {
			return kbdoc.Commit{}, ErrRecordingIncomplete
		}
		targetSilent := silent && (cur.RecapDue == nil || cur.RecapDue.Silent)
		cur.RecapAsks++
		cur.RecapTargets++
		cur.RecapDue = &RecapTarget{
			N: cur.RecapTargets, Reason: "asked", Base: cur.Base, Revision: cur.Revision,
			To: coverageTo(cur), At: now, Silent: targetSilent,
		}
		planRecap(cur)
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: rawMeta}},
		}, nil
	}); err != nil {
		return nil, err
	}
	return s.runDayRecap(ctx, did)
}

// RecapTarget is the meta.json due marker (same fields as the wire mirror).
type RecapTarget = matwire.RecapTarget

// coverageTo is how far the recording's text reaches: coverage.to when the
// phone sent one, duration otherwise (recordingwire.CoverageTo).
func coverageTo(m *Meta) float64 {
	if m.Coverage != nil {
		return m.Coverage.To
	}
	return m.Duration
}

func recapTargetFailed(t *RecapTarget) bool {
	return t.Fails >= sUnusableTries || t.Timeouts >= sTimeoutTries
}

func recapWaiting(t *RecapTarget, now time.Time) bool {
	return !t.RetryAt.IsZero() && t.RetryAt.After(now)
}

func planRecap(m *Meta) {
	switch {
	case m.Trimmed():
		m.RecapDue = nil
	case m.RecapDue != nil && recapTargetFailed(m.RecapDue):
		m.RecapState = stateFailed
	case m.RecapDue != nil:
		m.RecapState = statePending
	case m.RecapVersion > 0:
		m.RecapState = stateReady
	default:
		m.RecapState = ""
	}
}

func (s *Service) runDayRecap(ctx context.Context, did kbdoc.DomainID) (*dayRecapResult, error) {
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Kind != KindDay {
		return nil, errors.New("not an all-day recording")
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	segRaw, err := s.loadPart(ctx, did, kbdoc.DocSegments)
	if err != nil {
		return nil, err
	}
	var segs []matwire.RecordingSegment
	if len(segRaw) > 0 {
		if err := json.Unmarshal(segRaw, &segs); err != nil {
			return nil, err
		}
	}

	zone := s.zoneFor(m)
	lang := langCode(m.Language)
	start := m.StartedAt
	hasCoverage := m.Coverage != nil
	baseTo := coverageTo(m)
	lines, to := recapalgo.RecapLines(toRecapSegments(segs), baseTo, hasCoverage)
	if len(lines) == 0 {
		return nil, ErrRecordingIncomplete
	}
	gaps := recapCoverageGaps(m)
	chunks := recapalgo.DayChunks(lines, start, zone, to, gaps)
	selected, partial := recapalgo.SelectChunks(chunks)

	owner := swprompt.Owner{Owner: s.ownerNameOrDefault(), Language: languagePromptName(m.Language)}
	day := swprompt.Day{
		Pinned: m.Tagging.Pinned, Title: m.Title, Day: m.Day,
		Weekday: weekdayZH[start.In(zone).Weekday()], Zone: m.TZ, Language: m.Language,
		Part: m.Part,
	}

	// Chunk notes, kept in memory for this run (the intermediate notes book is
	// a host-owned runtime cache; the durable result is recap.json).
	noteParts := make([]recapalgo.NotePart, 0, len(selected))
	noted := map[int]bool{}
	for i, ch := range selected {
		from, toClock := chunkClocks(ch, start, zone)
		user := swprompt.DayInput{
			Day: day, From: from, To: toClock,
			Transcript: recapalgo.RenderDayLines(ch.Lines, start, zone),
		}
		raw, err := s.completeJSON(ctx, PurposeCompress, swprompt.DaySystem(owner), swprompt.DayUser(user), recapNoteTokens)
		if err != nil {
			return s.recordRecapFailure(ctx, did, err)
		}
		ans, err := decodeRecapAnswer(raw)
		if err != nil {
			return s.recordRecapFailure(ctx, did, err)
		}
		cn := recapalgo.ChunkNotes(ans, ch)
		noteParts = append(noteParts, recapalgo.NotesForDay(cn, recapNotePoints, recapNoteActions))
		for _, l := range ch.Lines {
			noted[l.N] = true
		}
		_ = i
	}

	meetings := []recapalgo.Meeting{}
	if s.meetings != nil {
		if ms, err := s.meetings(ctx, m, zone); err == nil {
			meetings = ms
		}
	}

	mergeChunks := make([]swprompt.DayChunk, 0, len(noteParts))
	for i, np := range noteParts {
		c := selected[i]
		from, toClock := chunkClocks(c, start, zone)
		dc := swprompt.DayChunk{From: from, To: toClock, Summary: np.Summary}
		for _, e := range np.Entries {
			de := swprompt.DayEntry{FromLine: e.FromLine, ToLine: e.ToLine, Kind: string(e.Kind), Title: e.Title}
			for _, p := range e.Points {
				de.Points = append(de.Points, swprompt.Note{Line: p.Line, Text: p.Text, Who: p.Who})
			}
			dc.Entries = append(dc.Entries, de)
		}
		for _, a := range np.Actions {
			dc.Actions = append(dc.Actions, swprompt.Note{Line: a.Line, Text: a.Text, Who: a.Who, By: a.By, DueDate: a.DueDate})
		}
		mergeChunks = append(mergeChunks, dc)
	}
	mergeIn := swprompt.DayMergeInput{
		Day: day, Meetings: promptMeetings(meetings), Chunks: mergeChunks, Partial: partial,
	}
	mergeRaw, err := s.completeJSON(ctx, PurposeCompress, swprompt.DayMergeSystem(owner), swprompt.DayMergeUser(mergeIn), recapMergeTokens)
	if err != nil {
		return s.recordRecapFailure(ctx, did, err)
	}
	mergeAns, err := decodeRecapAnswer(mergeRaw)
	if err != nil {
		return s.recordRecapFailure(ctx, did, err)
	}

	rc, err := recapalgo.BuildDayRecap(recapalgo.BuildInput{
		Day: m.Day, StartedAt: start, CoverageGaps: gaps, CoverTo: to,
		Answer: mergeAns, Read: lines, Noted: noted, Bounds: map[int]bool{}, Meetings: meetings,
	})
	if err != nil {
		return s.recordRecapFailure(ctx, did, err)
	}
	rc.Partial = partial
	final := m.Complete
	rc.Final = final

	clock := func(sec float64) string {
		return start.Add(time.Duration(sec * float64(time.Second))).In(zone).Format("15:04")
	}
	markdown := recapalgo.RenderDayRecap(rc, recapRenderOptions(lang, clock))

	// Version carry-forward.
	var oldDoc *recapDoc
	if raw, err := s.loadPart(ctx, did, kbdoc.DocRecap); err != nil {
		return nil, err
	} else if len(raw) > 0 {
		var old recapDoc
		if json.Unmarshal(raw, &old) == nil {
			oldDoc = &old
		}
	}
	version := m.RecapVersion + 1
	if oldDoc != nil && oldDoc.Version+1 > version {
		version = oldDoc.Version + 1
	}
	generatedAt := s.clock().UTC()

	// summary.md: the recap summary owns it unless the user locked the field.
	lockedSummary := containsString(m.Tagging.LockedFields, "summary")
	var summaryPart *kbdoc.DocPart
	var deleteSummary []kbdoc.DocKind
	if strings.TrimSpace(rc.Summary) != "" && !lockedSummary {
		summaryPart = &kbdoc.DocPart{Kind: kbdoc.DocSummary, Content: []byte(strings.TrimSpace(rc.Summary) + "\n")}
	} else if strings.TrimSpace(rc.Summary) == "" && !lockedSummary {
		deleteSummary = []kbdoc.DocKind{kbdoc.DocSummary}
	}

	var doc *recapDoc
	var silent bool
	var waitPush bool
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if cur.Trimmed() {
			return kbdoc.Commit{}, ErrTranscriptExpired
		}
		silent = cur.RecapDue != nil && cur.RecapDue.Silent
		waitPush = cur.RecapWait
		nextVersion := max(version, cur.RecapVersion+1)
		rcCopy := *rc
		rcCopy.Actions = append([]recapalgo.Action(nil), rc.Actions...)
		keepRecapTodos(&rcCopy, cur)
		attemptDoc := toRecapDoc(&rcCopy, markdown, nextVersion, cur.Revision, generatedAt, lang, final)
		docRaw, err := encodeDoc(attemptDoc)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		doc = attemptDoc
		cur.RecapVersion = nextVersion
		cur.RecapRev = cur.Revision
		cur.RecapText = m.TextRev
		if cur.RecapNotedText < m.TextRev {
			cur.RecapNotedText = m.TextRev
		}
		cur.RecapFinal = final
		cur.RecapState = stateReady
		cur.RecapDue = nil
		if final && cur.RecapFinalAt.IsZero() {
			cur.RecapFinalAt = generatedAt
		}
		cur.Updated = generatedAt
		cur.Name = deriveName(cur, s.zoneFor(cur))
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		docs := []kbdoc.DocPart{
			{Kind: kbdoc.DocRecap, Content: docRaw},
			{Kind: kbdoc.DocMeta, Content: rawMeta},
		}
		if summaryPart != nil {
			docs = append(docs, *summaryPart)
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         docs,
			DeleteDocs:   deleteSummary,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	// Arm delivery to channels not yet receipted unless this run served a silent
	// historical refresh without an already-waiting evening push.
	if (!silent || waitPush) && len(s.pushChannels) > 0 {
		if err := s.armRecapPush(ctx, did); err != nil {
			return nil, err
		}
		if _, err := s.PushDayRecaps(ctx, 1); err != nil {
			// Push failures are retried by the next round; generation itself succeeded.
			return &dayRecapResult{ID: did, Version: doc.Version, Final: final, Recap: doc}, nil
		}
	}
	return &dayRecapResult{ID: did, Version: doc.Version, Final: final, Recap: doc}, nil
}

const (
	recapNoteTokens  = 6000
	recapMergeTokens = 8000
	recapNotePoints  = 20
	recapNoteActions = 12
)

func recapCoverageGaps(m *Meta) []recapalgo.Gap {
	if m.Coverage == nil {
		return nil
	}
	out := make([]recapalgo.Gap, 0, len(m.Coverage.Gaps))
	for _, g := range m.Coverage.Gaps {
		out = append(out, recapalgo.Gap{From: g.From, To: g.To, Reason: recapalgo.GapReason(g.Reason)})
	}
	return out
}

func toRecapSegments(in []matwire.RecordingSegment) []recapalgo.Segment {
	out := make([]recapalgo.Segment, len(in))
	for i, sg := range in {
		out[i] = recapalgo.Segment{N: sg.N, Start: sg.Start, End: sg.End, Text: sg.Text}
	}
	return out
}

func chunkClocks(c recapalgo.Chunk, start time.Time, zone *time.Location) (string, string) {
	from := c.Hour.In(zone).Format("15:04")
	to := start.Add(time.Duration(c.End * float64(time.Second))).In(zone).Format("15:04")
	return from, to
}

func promptMeetings(in []recapalgo.Meeting) []swprompt.DayMeeting {
	out := make([]swprompt.DayMeeting, 0, len(in))
	for i, m := range in {
		out = append(out, swprompt.DayMeeting{
			N: i + 1, Kind: string(m.Ref.Kind), Title: m.Ref.Name, From: m.From, To: m.To,
		})
	}
	return out
}

func toRecapDoc(rc *recapalgo.Recap, markdown string, version int, revision int64, at time.Time, lang string, final bool) *recapDoc {
	d := &recapDoc{
		Version: version, Revision: revision, GeneratedAt: at, Day: rc.Day,
		Covers: recapSpan{From: rc.Covers.From, To: rc.Covers.To}, Final: final,
		Summary: rc.Summary, Partial: rc.Partial, Language: lang, Markdown: markdown,
	}
	if final {
		d.FinalReason = "complete"
	} else {
		d.FinalReason = "cutoff"
	}
	for _, g := range rc.Gaps {
		d.Gaps = append(d.Gaps, recapGap{From: g.From, To: g.To, Reason: string(g.Reason)})
	}
	for _, e := range rc.Timeline {
		en := recapEntry{From: e.From, To: e.To, Kind: string(e.Kind), Title: e.Title}
		if e.Meeting != nil {
			en.Meeting = &recapMeetingRef{Kind: string(e.Meeting.Kind), ID: string(e.Meeting.ID), Name: e.Meeting.Name}
		}
		for _, p := range e.Points {
			en.Points = append(en.Points, recapPoint{Text: p.Text, At: p.At, Who: p.Who})
		}
		d.Timeline = append(d.Timeline, en)
	}
	for _, a := range rc.Actions {
		d.Actions = append(d.Actions, recapAction{
			ID: string(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate, At: a.At, TodoID: string(a.TodoID),
		})
	}
	return d
}

func keepRecapTodos(rc *recapalgo.Recap, m *Meta) {
	todos := make([]recapalgo.Todo, 0, len(m.RecapTodos))
	for _, t := range m.RecapTodos {
		todos = append(todos, recapalgo.Todo{Task: t.Task, At: t.At, Todo: recapalgo.TodoID(t.Todo)})
	}
	recapalgo.KeepRecapTodos(rc.Actions, todos)
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func (s *Service) ownerNameOrDefault() string {
	if s.ownerName != "" {
		return s.ownerName
	}
	return "档案主人"
}

func (s *Service) recordRecapFailure(ctx context.Context, did kbdoc.DomainID, err error) (*dayRecapResult, error) {
	if isModelOutage(err) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return nil, err
	}
	now := s.clock()
	reason, timeout := classifyMinutesError(err)
	becameFailed := false
	_, commitErr := s.commitMeta(ctx, did, func(cur *Meta) {
		if cur.RecapDue == nil || cur.RecapDue.Base != cur.Base {
			silent := cur.RecapDue != nil && cur.RecapDue.Silent
			cur.RecapTargets++
			cur.RecapDue = &RecapTarget{
				N: cur.RecapTargets, Reason: "asked", Base: cur.Base,
				Revision: cur.Revision, To: coverageTo(cur), At: now, Silent: silent,
			}
		} else if cur.RecapDue.Revision < cur.Revision {
			cur.RecapDue.Revision = cur.Revision
			cur.RecapDue.To = coverageTo(cur)
		}
		prev := cur.RecapState
		cur.RecapDue.RetryAt = time.Time{}
		if timeout {
			cur.RecapDue.Timeouts++
			cur.RecapDue.RetryAt = now.Add(minutesRetryBackoff(cur.RecapDue.Timeouts))
		} else {
			cur.RecapDue.Fails++
		}
		planRecap(cur)
		becameFailed = prev != stateFailed && cur.RecapState == stateFailed
	})
	if commitErr != nil {
		return nil, commitErr
	}
	if becameFailed && s.notify.OnMinutesFailed != nil {
		if m, _, _, lerr := s.loadMeta(ctx, did); lerr == nil {
			s.notify.OnMinutesFailed(ctx, MinutesFailedEvent{ID: did, Revision: m.Revision, Reason: reason})
		}
	}
	return nil, err
}

// armRecapPush marks the recap due for delivery if channels remain.
func (s *Service) armRecapPush(ctx context.Context, did kbdoc.DomainID) error {
	_, err := s.commitMeta(ctx, did, func(m *Meta) {
		pending := s.pendingChannels(m)
		if len(pending) == 0 {
			m.RecapPush = false
			m.RecapPushed = true
			return
		}
		m.RecapPush = true
		m.RecapWait = false
		if m.RecapPushSince.IsZero() {
			m.RecapPushSince = s.clock().UTC()
		}
		m.RecapPushAt = s.clock().UTC()
	})
	return err
}

// pendingChannels returns configured channels not yet in the persistent receipt.
func (s *Service) pendingChannels(m *Meta) []string {
	var out []string
	for _, c := range s.pushChannels {
		if !containsString(m.RecapPushTook, c) {
			out = append(out, c)
		}
	}
	return out
}

// PushDayRecaps delivers due recaps to the notifier, advancing the persistent
// RecapPushTook receipt incrementally and keeping failed channels for retry.
func (s *Service) PushDayRecaps(ctx context.Context, max int) (int, error) {
	if s.notify.OnDayRecapWritten == nil || len(s.pushChannels) == 0 {
		return 0, nil
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	now := s.clock()
	n := 0
	for _, id := range ids {
		if n >= max {
			break
		}
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return n, err
		}
		if !exists || m.Kind != KindDay || !m.RecapPush {
			continue
		}
		if !m.RecapPushAt.IsZero() && m.RecapPushAt.After(now) {
			continue
		}
		raw, err := s.loadPart(ctx, id, kbdoc.DocRecap)
		if err != nil {
			return n, err
		}
		if len(raw) == 0 {
			continue
		}
		var rc recapDoc
		if err := json.Unmarshal(raw, &rc); err != nil {
			return n, err
		}
		pending := s.pendingChannels(m)
		took, pushErr := s.notify.OnDayRecapWritten(ctx, DayRecapWrittenEvent{
			ID: id, Revision: m.Revision, Version: rc.Version, PendingChannels: pending,
		})
		// Merge the channels that accepted even when the call returned an
		// error: successful destinations are never pushed twice.
		merged := recapalgo.TookPush(m.RecapPushTook, took)
		_, commitErr := s.commitMeta(ctx, id, func(cur *Meta) {
			cur.RecapPushTook = merged
			if pushErr != nil {
				cur.RecapPushTries++
				wait := time.Minute << min(cur.RecapPushTries-1, 4)
				cur.RecapPushAt = s.clock().Add(wait).UTC()
				return
			}
			if len(s.pendingChannels(cur)) == 0 {
				cur.RecapPush = false
				cur.RecapPushed = true
				cur.RecapPushTries = 0
				cur.RecapPushAt = time.Time{}
				cur.RecapPushSince = time.Time{}
			} else {
				// The callback reported success but not all channels took it;
				// retry the remainder shortly.
				cur.RecapPushTries++
				cur.RecapPushAt = s.clock().Add(time.Minute).UTC()
			}
		})
		if commitErr != nil {
			return n, commitErr
		}
		n++
		if pushErr != nil {
			// Partial delivery is durable; continue with other records but
			// the failed channels retry on a later round.
			continue
		}
	}
	return n, nil
}
