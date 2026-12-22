package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	swprompt "github.com/nwverse/persona/server/extensions/recording/summarywriter/prompts"
)

// MinutesResult reports one successful minutes generation.
type minutesResult struct {
	ID       kbdoc.DomainID
	Version  int
	Revision int64
	Quiet    bool
	Minutes  *minutesDoc
}

// MinutesResult is the exported alias of the unexported result record.
type MinutesResult = minutesResult

// minutes tuning, mirroring the legacy writers' call sizes.
const (
	minutesOneCall       = 16000
	minutesChunk         = 12000
	minutesMaxChunks     = 40
	minutesTokens        = 6000
	minutesMergeTokens   = 8000
	minutesMergeItems    = 100
	minutesMergeDebate   = 24
	minutesMaxSplitDepth = 3
)

// WriteMinutes generates minutes for up to max due meetings, newest first.
// It returns the number of minutes documents written. A model outage that is
// neither an unusable answer nor a timeout stops the round (the records stay
// pending) so the host does not burn the queue against a paused model.
func (s *Service) WriteMinutes(ctx context.Context, max int) (int, error) {
	if max <= 0 {
		max = 10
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
		if !exists || !minutesDue(m, now) {
			continue
		}
		todo = append(todo, dueItem{id, m})
	}
	// Newest started first, mirroring the legacy selection.
	sortDueNewest(todo)
	n := 0
	for _, d := range todo {
		if n >= max || ctx.Err() != nil {
			break
		}
		if _, err := s.runMinutes(ctx, d.id, false); err != nil {
			switch {
			case isModelOutage(err):
				// Paused/unreachable model: leave the queue and stop the round.
				return n, nil
			case isClassifiedMinutesFailure(err):
				// The failure counter/state was already persisted; continue with
				// the other due recordings, as the legacy round does.
				continue
			default:
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// AskMinutes arms a manual minutes request and generates it immediately.
func (s *Service) AskMinutes(ctx context.Context, id string) (*MinutesResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return nil, errors.New("day recordings use WriteDayRecaps/AskDayRecap")
	}
	if !m.Complete || m.Chars == 0 {
		return nil, ErrRecordingIncomplete
	}
	if err := s.armMinutesAsk(ctx, did); err != nil {
		return nil, err
	}
	return s.runMinutes(ctx, did, false)
}

// AskMinutesSilent re-runs minutes without pushing a notification. It mirrors
// the silent refresh used after photo/material changes; it never downgrades a
// non-silent manual request's push expectation.
func (s *Service) AskMinutesSilent(ctx context.Context, id string, silent bool) (*MinutesResult, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	if !silent {
		return s.AskMinutes(ctx, id)
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return nil, errors.New("day recordings use WriteDayRecaps/AskDayRecap")
	}
	if !m.Complete || m.Chars == 0 {
		return nil, ErrRecordingIncomplete
	}
	if err := s.armMinutesQuiet(ctx, did); err != nil {
		return nil, err
	}
	return s.runMinutes(ctx, did, true)
}

// armMinutesAsk persists the manual-ask invalidation.
func (s *Service) armMinutesAsk(ctx context.Context, did kbdoc.DomainID) error {
	_, err := s.commitMeta(ctx, did, func(m *Meta) {
		m.MinutesAsked = true
		m.MatchedRev = 0
		m.MinutesRev = 0
		clearMinutesFailures(m)
		m.MinutesAsks++
		planMinutes(m)
	})
	return err
}

func quietMinutes(m *Meta) bool {
	return m.MinutesQuiet > 0 && m.MinutesQuiet == m.MinutesAsks
}

// armMinutesQuiet arms a photo/material-triggered quiet regeneration without
// downgrading an already-pending non-silent request.
func (s *Service) armMinutesQuiet(ctx context.Context, did kbdoc.DomainID) error {
	_, err := s.commitMeta(ctx, did, func(m *Meta) {
		pendingFirst := m.MinutesState == "" && m.MinutesVersion == 0 && m.MinutesRev == 0
		pendingNonSilent := (m.MinutesState == statePending || pendingFirst) && !quietMinutes(m)
		m.MinutesRev = 0
		clearMinutesFailures(m)
		m.MinutesAsks++
		if !pendingNonSilent {
			m.MinutesQuiet = m.MinutesAsks
		}
		planMinutes(m)
	})
	return err
}

func clearMinutesFailures(m *Meta) {
	m.MinutesFails, m.MinutesFailRev, m.MinutesFailReason, m.MinutesTimeouts = 0, 0, "", 0
	m.MinutesRetryAt = time.Time{}
}

// minutesDue reports whether a meeting is waiting for minutes.
func minutesDue(m *Meta, now time.Time) bool {
	if m.Kind == KindDay || m.Trimmed() {
		return false
	}
	if !m.Complete || m.Chars == 0 {
		return false
	}
	if !m.MinutesRetryAt.IsZero() && m.MinutesRetryAt.After(now) {
		return false
	}
	if m.MinutesState == stateFailed {
		return false
	}
	if m.MinutesRev >= m.Revision && m.MinutesState == stateReady {
		return false
	}
	return true
}

type collectedPart struct {
	lines  []minutesalgo.Line
	answer minutesalgo.Answer
}

// runMinutes executes one generation and persists it.
func (s *Service) runMinutes(ctx context.Context, did kbdoc.DomainID, quiet bool) (*minutesResult, error) {
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}
	if !m.Complete || m.Chars == 0 || m.Kind == KindDay {
		return nil, ErrRecordingIncomplete
	}

	segRaw, err := s.loadPart(ctx, did, kbdoc.DocSegments)
	if err != nil {
		return nil, err
	}
	var segs []wire.RecordingSegment
	if len(segRaw) > 0 {
		if err := json.Unmarshal(segRaw, &segs); err != nil {
			return nil, err
		}
	}
	photos, arts, err := s.loadBooks(ctx, did)
	if err != nil {
		return nil, err
	}
	lines, materialsTruncated := buildMinutesLines(segs, photos, arts)
	if len(lines) == 0 {
		return nil, ErrRecordingIncomplete
	}

	zone := s.zoneFor(m)
	lang := langCode(m.Language)
	owner := s.promptOwner(m, lang, photos, arts)
	chunks, partial := minutesalgo.ChunkLines(lines, minutesOneCall, minutesChunk, minutesMaxChunks)
	if len(chunks) == 0 {
		return nil, ErrRecordingIncomplete
	}

	start := m.StartedAt
	end := recordingEndTime(m)
	meetingInput := swprompt.MeetingInput{
		Pinned: m.Tagging.Pinned, Title: s.recordingTitle(m), Meeting: meetingName(m),
		Location: calendarLocation(m), Weekday: weekdayZH[start.In(zone).Weekday()],
		Language: m.Language, Start: start.In(zone), End: end.In(zone),
		Minutes: int(m.Duration / 60),
	}
	if m.Calendar != nil {
		meetingInput.Attendees = m.Calendar.Attendees
	}

	var (
		answer minutesalgo.Answer
		read   []minutesalgo.Line
	)
	if len(chunks) == 1 {
		chunk := chunks[0]
		user := swprompt.MinutesInput{
			MeetingInput: meetingInput, Part: 1, Parts: 1,
			Transcript: minutesalgo.RenderMinutesLines(chunk, start, zone),
		}
		raw, err := s.completeMinutesJSON(ctx, owner, swprompt.MinutesUser(user), minutesTokens)
		if err != nil {
			return s.recordMinutesFailure(ctx, did, err)
		}
		ans, err := decodeMinutesAnswer(raw)
		if err != nil {
			return s.recordMinutesFailure(ctx, did, err)
		}
		answer, read = ans, chunk
	} else {
		collected := make([]collectedPart, 0, len(chunks))
		for i, chunk := range chunks {
			user := swprompt.MinutesInput{
				MeetingInput: meetingInput, Part: i + 1, Parts: len(chunks),
				Transcript: minutesalgo.RenderMinutesLines(chunk, start, zone),
			}
			raw, err := s.completeMinutesJSON(ctx, owner, swprompt.MinutesUser(user), minutesTokens)
			if err != nil {
				return s.recordMinutesFailure(ctx, did, err)
			}
			ans, err := decodeMinutesAnswer(raw)
			if err != nil {
				return s.recordMinutesFailure(ctx, did, err)
			}
			collected = append(collected, collectedPart{lines: chunk, answer: ans})
		}
		merged, mergedRead, err := s.mergeMinutes(ctx, owner, meetingInput, collected, start, zone, m)
		if err != nil {
			return s.recordMinutesFailure(ctx, did, err)
		}
		answer, read = merged, mergedRead
	}

	people, joined := minutesPeople(m)
	built, _, err := minutesalgo.BuildMinutes(minutesalgo.BuildInput{
		Answer: answer, Read: read, Zone: zone, Language: lang,
		RecordingTitle: m.Title, CalendarTitle: calendarTitle(m),
		UntitledTitle: m.Name, ModelTitle: livealgoTitleLine(answer.Title),
		When:  minutesalgo.MinutesWhen(start, end, zone),
		Start: start, End: end, Day: start.In(zone).Format(time.DateOnly),
		CalendarLocation: calendarLocation(m), People: people, Joined: joined,
		CalendarAttendees: calendarAttendees(m),
	})
	if err != nil {
		return s.recordMinutesFailure(ctx, did, err)
	}
	built.Partial = partial
	built.MaterialsTruncated = materialsTruncated
	built.References = minutesalgo.BuildReferences(referenceSources(arts), citedSet(built))
	clock := func(sec float64) string {
		return "[" + start.Add(time.Duration(sec*float64(time.Second))).In(zone).Format("15:04:05") + "] "
	}
	renderOpts := minutesRenderOptions(lang, clock, minutesalgo.EscapeStars, func(p minutesalgo.StoredPosition) string {
		if p.Who != "" {
			return "（" + p.Who + "）"
		}
		return ""
	})
	if built.Overview != nil {
		built.Markdown = minutesalgo.RenderOverview(built, renderOpts)
	} else {
		built.Markdown = minutesalgo.RenderMinutes(built, renderOpts)
	}

	// Carry forward the previous version and confirmed todos.
	var oldDoc *minutesDoc
	if raw, err := s.loadPart(ctx, did, kbdoc.DocMinutes); err != nil {
		return nil, err
	} else if len(raw) > 0 {
		var old minutesDoc
		if json.Unmarshal(raw, &old) == nil {
			oldDoc = &old
		}
	}
	version := m.MinutesVersion + 1
	if oldDoc != nil && oldDoc.Version+1 > version {
		version = oldDoc.Version + 1
	}
	var todoIDs []string
	if oldDoc != nil {
		todoIDs = keepTodosOnBuilt(built, oldDoc)
	}
	generatedAt := s.clock().UTC()
	doc := toMinutesDoc(built, int64(version), m.Revision, generatedAt, lang)
	for i, tid := range todoIDs {
		if i < len(doc.Actions) {
			doc.Actions[i].TodoID = tid
		}
	}
	doc.Markdown = built.Markdown

	modelTitle := built.ModelTitle
	startAsks := m.MinutesAsks
	startedQuiet := quiet && quietMinutes(m)
	effectiveQuiet := startedQuiet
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
		alreadySettled := cur.MinutesState == stateReady && cur.MinutesRev >= cur.Revision
		effectiveQuiet = startedQuiet && cur.Revision == m.Revision && (quietMinutes(cur) || (cur.MinutesAsks > startAsks && alreadySettled))
		// A CAS retry may follow a concurrent minutes write: never reuse a
		// version that already exists.
		nextVersion := max(version, cur.MinutesVersion+1)
		doc.Version = nextVersion
		doc.Revision = cur.Revision
		docRaw, err := encodeDoc(doc)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		cur.MinutesVersion = nextVersion
		cur.MinutesRev = cur.Revision
		cur.MinutesState = stateReady
		clearMinutesFailures(cur)
		if cur.MinutesAsks == startAsks || !quietMinutes(cur) {
			cur.MinutesQuiet = 0
		}
		if modelTitle != "" && cur.AITitleFrom != "summary" && cur.AITitleFrom != "minutes" {
			cur.AITitle, cur.AITitleFrom = modelTitle, "minutes"
		}
		cur.Updated = generatedAt
		cur.Name = deriveName(cur, s.zoneFor(cur))
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMinutes, Content: docRaw},
				{Kind: kbdoc.DocMeta, Content: rawMeta},
			},
		}, nil
	})
	if err != nil {
		return nil, err
	}

	result := &minutesResult{ID: did, Version: doc.Version, Revision: doc.Revision, Quiet: effectiveQuiet, Minutes: doc}
	if !effectiveQuiet && s.notify.OnMinutesWritten != nil {
		s.notify.OnMinutesWritten(ctx, MinutesWrittenEvent{ID: did, Revision: doc.Revision, Version: doc.Version})
	}
	return result, nil
}

// completeMinutesJSON calls the model with the minutes system prompt.
func (s *Service) completeMinutesJSON(ctx context.Context, owner swprompt.Owner, user string, maxTokens int) ([]byte, error) {
	return s.completeJSON(ctx, PurposeMeetingMinutes, swprompt.MinutesSystem(owner), user, maxTokens)
}

func (s *Service) completeJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	if s.model == nil {
		return nil, ErrModelUnavailable
	}
	raw, err := s.model.CompleteJSON(ctx, purpose, system, user, maxTokens)
	if err != nil {
		return nil, wrapModelError(err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, ErrModelNoObject
	}
	return raw, nil
}

// recordMinutesFailure applies the legacy failure counters and state plan.
func (s *Service) recordMinutesFailure(ctx context.Context, did kbdoc.DomainID, err error) (*minutesResult, error) {
	if isModelOutage(err) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return nil, err
	}
	now := s.clock()
	reason, timeout := classifyMinutesError(err)
	becameFailed := false
	_, commitErr := s.commitMeta(ctx, did, func(cur *Meta) {
		prevState := cur.MinutesState
		cur.MinutesFailRev = cur.Revision
		cur.MinutesFailReason = reason
		if timeout {
			cur.MinutesTimeouts++
			cur.MinutesRetryAt = now.Add(minutesRetryBackoff(cur.MinutesTimeouts))
		} else {
			cur.MinutesFails++
		}
		planMinutes(cur)
		becameFailed = prevState != stateFailed && cur.MinutesState == stateFailed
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

// commitMeta reads the current meta and commits a mutated copy.
func (s *Service) commitMeta(ctx context.Context, did kbdoc.DomainID, mutate func(*Meta)) (kbdoc.CommitReceipt, error) {
	return s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		mutate(cur)
		raw, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
		}, nil
	})
}

// planMinutes mirrors recordingwire.PlanMinutes.
func planMinutes(m *Meta) {
	switch {
	case m.Trimmed():
		m.MinutesState = stateReady
	case m.Complete && m.Chars == 0:
		m.MinutesState = ""
	case m.MinutesRev > 0 && m.MinutesRev >= m.Revision:
		m.MinutesState = stateReady
	case m.MinutesFailRev == m.Revision && (m.MinutesFails >= sUnusableTries || m.MinutesTimeouts >= sTimeoutTries):
		m.MinutesState = stateFailed
	default:
		m.MinutesState = statePending
	}
}

const (
	sUnusableTries = 3
	sTimeoutTries  = 4
)

func minutesRetryBackoff(timeouts int) time.Duration {
	shift := min(timeouts-1, 8)
	return 2 * time.Minute << shift
}

// classifyMinutesError maps a model error to the failure reason and whether it
// is a timeout-style retry.
func classifyMinutesError(err error) (reason string, timeout bool) {
	switch {
	case errors.Is(err, ErrModelTimeout):
		return failTimeout, true
	case errors.Is(err, ErrModelTruncated):
		return failTruncated, false
	case errors.Is(err, ErrModelRefused):
		return failRefused, false
	case errors.Is(err, minutesalgo.ErrMinutesUnusable), errors.Is(err, ErrModelNoObject):
		return failUnusable, false
	default:
		return failUnusable, false
	}
}

// isModelOutage reports errors that should stop the whole round.
func isModelOutage(err error) bool {
	return errors.Is(err, ErrModelUnavailable) || errors.Is(err, ErrModelPaused)
}

// isClassifiedMinutesFailure reports a per-record failure already persisted by
// recordMinutesFailure (unusable/truncated/refused/timeout).
func isClassifiedMinutesFailure(err error) bool {
	return errors.Is(err, ErrModelTimeout) || errors.Is(err, ErrModelTruncated) ||
		errors.Is(err, ErrModelRefused) || errors.Is(err, ErrModelNoObject) ||
		errors.Is(err, minutesalgo.ErrMinutesUnusable)
}

// Model sentinels the host adapter/fakes wrap.
var (
	ErrModelUnavailable = errors.New("model unavailable")
	ErrModelPaused      = errors.New("model paused")
	ErrModelTimeout     = errors.New("model call timed out")
	ErrModelTruncated   = errors.New("model answer truncated")
	ErrModelRefused     = errors.New("model refused")
	ErrModelNoObject    = errors.New("model returned no object")
)

// wrapModelError maps a raw adapter error onto the classified sentinels when
// the adapter did not wrap them itself.
func wrapModelError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, ErrModelTimeout), strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return fmt.Errorf("%w: %v", ErrModelTimeout, err)
	case errors.Is(err, ErrModelTruncated), strings.Contains(msg, "truncated"):
		return fmt.Errorf("%w: %v", ErrModelTruncated, err)
	case errors.Is(err, ErrModelRefused), strings.Contains(msg, "refused"):
		return fmt.Errorf("%w: %v", ErrModelRefused, err)
	case errors.Is(err, ErrModelPaused), strings.Contains(msg, "paused"):
		return fmt.Errorf("%w: %v", ErrModelPaused, err)
	case errors.Is(err, ErrModelUnavailable), strings.Contains(msg, "unavailable"), strings.Contains(msg, "503"):
		return fmt.Errorf("%w: %v", ErrModelUnavailable, err)
	default:
		return err
	}
}
