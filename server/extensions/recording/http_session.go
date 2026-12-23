package recordingext

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/meetingprompts"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

const (
	roleFullHeader      = "X-Persona-Role"
	roleFullValue       = "full"
	roleExtensionValue  = "extension"
	maxMeetingSendBody  = 32 << 20
	maxAskBody          = 64 << 10
	maxKeepBody         = 1 << 10
	maxHandoffBody      = 64 << 10
	maxMeetingTextRunes = 8000
	maxAskQuestionRunes = 1000
	heardSeconds        = livealgo.HeardSeconds
)

type attendanceRequest struct {
	Attendance string `json:"attendance"`
}

type askRunKey struct {
	recordingID string
	askID       string
}

func fullRole(r *http.Request) bool {
	roles := r.Header.Values(roleFullHeader)
	return len(roles) == 0 || (len(roles) == 1 && strings.TrimSpace(roles[0]) == roleFullValue)
}

func todoWriterRole(r *http.Request) bool {
	if fullRole(r) {
		return true
	}
	roles := r.Header.Values(roleFullHeader)
	return len(roles) == 1 && strings.TrimSpace(roles[0]) == roleExtensionValue
}

func requireFullCaller(w http.ResponseWriter, r *http.Request) bool {
	if fullRole(r) {
		return true
	}
	writeAPIError(w, http.StatusForbidden, "forbidden", "full recording credentials are required")
	return false
}

func requireTodoWriter(w http.ResponseWriter, r *http.Request) bool {
	if todoWriterRole(r) {
		return true
	}
	writeAPIError(w, http.StatusForbidden, "forbidden", "this credential may not change to-dos")
	return false
}

// validRecordingID checks the legacy lowercase UUID shape.
func validRecordingID(raw string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if len(id) != 36 {
		return id, false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return id, false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return id, false
			}
		}
	}
	return id, true
}

func givenJSONField(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

// ---- POST /{id}/ask ----

type askBody struct {
	ID       string
	Question string
	At       *float64
	LiveNext *int
	Spoken   bool
	Captions bool
}

func parseAskBody(raw []byte) (askBody, *recordingAPIError) {
	var in struct {
		ID       json.RawMessage `json:"id"`
		Question json.RawMessage `json:"question"`
		At       json.RawMessage `json:"at"`
		LiveNext json.RawMessage `json:"live_next"`
		Spoken   json.RawMessage `json:"spoken"`
	}
	var req askBody
	if err := json.Unmarshal(raw, &in); err != nil {
		body := newRecordingAPIError("bad_json", "bad_json: "+err.Error())
		return req, &body
	}
	var id string
	if json.Unmarshal(in.ID, &id) != nil {
		body := newRecordingAPIError("bad_ask_id", "id must be a recording UUID")
		return req, &body
	}
	var ok bool
	if req.ID, ok = validRecordingID(id); !ok {
		body := newRecordingAPIError("bad_ask_id", "id must be a recording UUID")
		return req, &body
	}
	bad := func(field string) *recordingAPIError {
		body := newRecordingAPIError("bad_ask_field", "invalid field: "+field)
		return &body
	}
	if givenJSONField(in.Question) && json.Unmarshal(in.Question, &req.Question) != nil {
		return req, bad("question")
	}
	req.Question = strings.TrimSpace(req.Question)
	if utf8.RuneCountInString(req.Question) > maxAskQuestionRunes {
		body := newRecordingAPIError("question_too_long", fmt.Sprintf("question is at most %d characters", maxAskQuestionRunes))
		return req, &body
	}
	if givenJSONField(in.At) {
		var at float64
		if json.Unmarshal(in.At, &at) != nil {
			return req, bad("at")
		}
		req.At = &at
	}
	if givenJSONField(in.LiveNext) {
		n, ok := livealgo.WholeNumber(in.LiveNext)
		if !ok || n < 0 {
			return req, bad("live_next")
		}
		next := int(n)
		req.LiveNext = &next
	}
	if givenJSONField(in.Spoken) && json.Unmarshal(in.Spoken, &req.Spoken) != nil {
		return req, bad("spoken")
	}
	if req.Question == "" && req.At == nil {
		body := newRecordingAPIError("no_question", "a question or an at time is required")
		return req, &body
	}
	req.Spoken = req.Spoken && req.Question != ""
	return req, nil
}

func (a *recordingAPI) handleAsk(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxAskBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	req, bad := parseAskBody(raw)
	if bad != nil {
		writeJSON(w, http.StatusBadRequest, bad)
		return
	}
	ask, done, err := a.askStart(r.Context(), id, state, req, r.Header.Get("X-Persona-Lang"))
	switch {
	case errors.Is(err, meetingroom.ErrOpIDReused):
		writeAPIError(w, http.StatusConflict, "op_id_reused", "this id was used for another question")
		return
	case errors.Is(err, meetingroom.ErrAsksFull):
		writeAPIError(w, http.StatusConflict, "asks_full", "this meeting has all the questions it can keep")
		return
	case errors.Is(err, meetingroom.ErrAskBusy):
		writeAPIError(w, http.StatusTooManyRequests, "ask_busy", "two questions of this meeting are being answered")
		return
	case errors.Is(err, meetingroom.ErrMeetingEnded):
		writeAPIError(w, http.StatusConflict, "meeting_ended", "the meeting has ended: ask in its follow-up")
		return
	case errors.Is(err, docwriter.ErrNotAttending):
		writeAPIError(w, http.StatusConflict, "not_attending", "Persona does not attend this recording")
		return
	case errors.Is(err, docwriter.ErrReadOnly):
		writeAPIError(w, http.StatusForbidden, "kb_read_only", "knowledge base is read-only")
		return
	case err != nil:
		writeMeetingRouteError(w, err)
		return
	}
	if done != nil {
		hold := time.NewTimer(a.app.askHoldOr() - time.Since(start))
		select {
		case <-done:
		case <-hold.C:
		case <-r.Context().Done():
		}
		hold.Stop()
		if l, lerr := a.app.readLiveDoc(r.Context(), id); lerr == nil {
			if now := findLiveAsk(l.Asks, ask.ID); now != nil {
				ask = *now
			}
		}
	}
	status := http.StatusOK
	if ask.State == "pending" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, struct {
		Ask askView `json:"ask"`
	}{Ask: viewAsk(ask)})
}

func findLiveAsk(asks []docwriter.LiveAsk, id string) *docwriter.LiveAsk {
	for i := range asks {
		if strings.EqualFold(asks[i].ID, id) {
			return &asks[i]
		}
	}
	return nil
}

func (a *recordingAPI) askStart(ctx context.Context, id string, state *docwriter.RecordingState,
	req askBody, reqLang string) (docwriter.LiveAsk, <-chan struct{}, error) {
	if state == nil || state.Meta == nil {
		return docwriter.LiveAsk{}, nil, docwriter.ErrNotFound
	}
	if state.Meta.Trimmed() {
		return docwriter.LiveAsk{}, nil, docwriter.ErrTranscriptExpired
	}
	role := state.AttendanceRole
	if role != "listener" && role != "participant" {
		return docwriter.LiveAsk{}, nil, docwriter.ErrNotAttending
	}
	if state.RoomMeeting && state.Room != nil && (state.Room.State == "ended" || state.Room.State == "deleted") {
		return docwriter.LiveAsk{}, nil, meetingroom.ErrMeetingEnded
	}
	live, err := a.app.readLiveDoc(ctx, id)
	if err != nil {
		return docwriter.LiveAsk{}, nil, err
	}
	// Settle pending asks left by a previous process as interrupted,
	// updating only the stale rows under CAS so a concurrent answer stays.
	a.settleStaleAsks(ctx, id, &live)

	a.app.askMu.Lock()
	if a.app.askRunning == nil {
		a.app.askRunning = map[askRunKey]chan struct{}{}
	}
	key := askRunKey{recordingID: id, askID: req.ID}
	var existing *docwriter.LiveAsk
	for i := range live.Asks {
		if strings.EqualFold(live.Asks[i].ID, req.ID) {
			existing = &live.Asks[i]
			break
		}
	}
	retry := false
	if existing != nil {
		same := existing.QuestionSent == req.Question &&
			sameOptionalFloat(existing.At, req.At) &&
			existing.Spoken == req.Spoken && existing.Captions == req.Captions
		if !same {
			a.app.askMu.Unlock()
			return docwriter.LiveAsk{}, nil, meetingroom.ErrOpIDReused
		}
		if existing.State != "failed" {
			ch := a.app.askRunning[key]
			ask := *existing
			a.app.askMu.Unlock()
			return ask, ch, nil
		}
		retry = true
	}
	kept := len(live.Asks)
	if retry {
		kept--
	}
	if kept >= 100 {
		a.app.askMu.Unlock()
		return docwriter.LiveAsk{}, nil, meetingroom.ErrAsksFull
	}
	running := 0
	for k, ch := range a.app.askRunning {
		if k.recordingID != id || ch == nil {
			continue
		}
		select {
		case <-ch:
		default:
			running++
		}
	}
	if running >= 2 {
		a.app.askMu.Unlock()
		return docwriter.LiveAsk{}, nil, meetingroom.ErrAskBusy
	}
	now := time.Now().UTC().Truncate(time.Second)
	ask := docwriter.LiveAsk{
		ID: req.ID, QuestionSent: req.Question, At: req.At, LiveNext: req.LiveNext,
		State: "pending", Sources: []docwriter.AskSource{}, AskedAt: now, Spoken: req.Spoken,
		Captions: false,
	}
	switch {
	case req.Question == "":
		ask.QuestionSource, ask.Captions = "heard", req.Captions
	case req.Spoken:
		ask.QuestionSource, ask.Question = "spoken", oneLineText(req.Question)
	default:
		ask.QuestionSource, ask.Question = "typed", oneLineText(req.Question)
	}
	ask.Speak = role == "participant"
	ask.Lang = cmp.Or(strings.TrimSpace(state.Meta.Language), strings.TrimSpace(reqLang))
	if retry {
		ask.Via = existing.Via
		ask.Attempts = existing.Attempts
	}
	live, err = a.app.replaceAsk(ctx, id, ask)
	if err != nil {
		a.app.askMu.Unlock()
		return docwriter.LiveAsk{}, nil, err
	}
	ch := make(chan struct{})
	a.app.askRunning[key] = ch
	a.app.askMu.Unlock()
	a.app.publishLiveEvent(id, []string{"asks"}, map[string]int64{"asks": live.AsksRev})
	// Acquire the continuation admission while this request still holds its
	// own admission so the active count never reaches zero before the answer
	// worker is tracked by drain.
	release := a.app.gate.admitFollowUp()
	go a.answerAsk(id, ask, state, ch, release)
	return ask, ch, nil
}

func sameOptionalFloat(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func oneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }

// settleStaleAsks marks pending asks not owned by this process as
// interrupted. Each stale ask is updated under CAS in the live document; an
// ask answered or retried concurrently is left untouched, and the caller's
// snapshot is refreshed from the durable document afterwards.
func (a *recordingAPI) settleStaleAsks(ctx context.Context, id string, live *docwriter.Live) bool {
	type candidate struct {
		id      string
		askedAt time.Time
	}
	var stale []candidate
	a.app.askMu.Lock()
	for i := range live.Asks {
		ask := live.Asks[i]
		if ask.State != "pending" {
			continue
		}
		key := askRunKey{recordingID: id, askID: strings.ToLower(ask.ID)}
		if ch := a.app.askRunning[key]; ch != nil {
			select {
			case <-ch:
			default:
				continue
			}
		}
		stale = append(stale, candidate{id: ask.ID, askedAt: ask.AskedAt})
	}
	a.app.askMu.Unlock()
	changed := false
	refresh := false
	for _, c := range stale {
		_, err := a.app.updateAsk(ctx, id, c.id, func(cur *docwriter.LiveAsk) error {
			if !cur.AskedAt.Equal(c.askedAt) {
				return docwriter.ErrLiveStale
			}
			cur.State, cur.Error, cur.Answer = "failed", "interrupted", ""
			cur.Sources = []docwriter.AskSource{}
			cur.AnsweredAt = nil
			return nil
		})
		switch {
		case err == nil:
			changed = true
			refresh = true
		case errors.Is(err, docwriter.ErrLiveStale):
			// Another settlement, answer or retry won the CAS: the caller's
			// snapshot must be refreshed so an existing failed ask can retry
			// instead of reading as pending.
			refresh = true
		}
	}
	if refresh {
		if fresh, err := a.app.readLiveDoc(ctx, id); err == nil {
			*live = fresh
		}
	}
	return changed
}

func (a *recordingAPI) finishAskRun(id, askID string, ch chan struct{}) {
	a.app.askMu.Lock()
	key := askRunKey{recordingID: id, askID: strings.ToLower(askID)}
	if a.app.askRunning[key] == ch {
		delete(a.app.askRunning, key)
	}
	a.app.askMu.Unlock()
	close(ch)
}

func (a *recordingAPI) answerAsk(id string, ask docwriter.LiveAsk, state *docwriter.RecordingState, done chan struct{}, release func()) {
	defer release()
	defer a.finishAskRun(id, ask.ID, done)
	ctx, cancel := context.WithTimeout(context.Background(), a.app.askTimeoutOr())
	defer cancel()
	out := a.answerOneAsk(ctx, id, ask, state)
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	live, err := a.app.updateAsk(context.Background(), id, ask.ID, func(cur *docwriter.LiveAsk) error {
		if !cur.AskedAt.Equal(ask.AskedAt) {
			return docwriter.ErrLiveStale
		}
		cur.Question = out.Question
		cur.State = out.State
		cur.Answer = out.Answer
		cur.Error = out.Error
		cur.Sources = out.Sources
		cur.AnsweredAt = out.AnsweredAt
		if out.Via != "" {
			cur.Via = out.Via
		}
		if out.Heard != nil {
			cur.Heard = out.Heard
		}
		return nil
	})
	if err == nil {
		if out.State == "answered" {
			a.app.publishLiveEvent(id, []string{"asks"}, map[string]int64{"asks": live.AsksRev})
		}
	}
}

func failedAsk(ask docwriter.LiveAsk, why string) docwriter.LiveAsk {
	ask.State, ask.Error, ask.Answer = "failed", why, ""
	ask.Sources = []docwriter.AskSource{}
	ask.AnsweredAt = nil
	return ask
}

func liveSegmentsOf(l docwriter.Live) []livealgo.Segment {
	out := make([]livealgo.Segment, len(l.Segments))
	for i, sg := range l.Segments {
		out[i] = livealgo.Segment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source}
	}
	return out
}

func (a *recordingAPI) awaitHeard(ctx context.Context, id string, ask docwriter.LiveAsk) (livealgo.Segment, []docwriter.LiveSegment, error) {
	deadline := time.Now().Add(a.app.askLiveWaitOr())
	for {
		live, err := a.app.readLiveDoc(ctx, id)
		if err != nil {
			return livealgo.Segment{}, nil, err
		}
		if ask.LiveNext == nil || len(live.Segments) >= *ask.LiveNext || !time.Now().Before(deadline) {
			if ask.At == nil {
				return livealgo.Segment{}, nil, nil
			}
			got := livealgo.HeardLines(liveSegmentsOf(live), *ask.At)
			heard := make([]docwriter.LiveSegment, len(got))
			for i, sg := range got {
				heard[i] = docwriter.LiveSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source}
			}
			return livealgo.Segment{}, heard, nil
		}
		t := time.NewTimer(a.app.askLivePollOr())
		select {
		case <-ctx.Done():
			t.Stop()
			return livealgo.Segment{}, nil, ctx.Err()
		case <-t.C:
		}
	}
}

func (a *recordingAPI) answerOneAsk(ctx context.Context, id string, ask docwriter.LiveAsk, state *docwriter.RecordingState) docwriter.LiveAsk {
	if state.RoomMeeting && state.Room != nil && state.Room.State == "ready" && state.Room.SessionID != "" && a.app.sessions != nil {
		text := ask.Question
		var heard []docwriter.LiveSegment
		if ask.QuestionSource == "heard" {
			_, h, err := a.awaitHeard(ctx, id, ask)
			if err != nil || len(h) == 0 {
				return failedAsk(ask, "nothing_heard")
			}
			heard = h
			parts := make([]string, len(h))
			for i, sg := range h {
				parts[i] = oneLineText(sg.Text)
			}
			text = strings.Join(parts, " ")
		}
		nextK := 1
		for _, attempt := range ask.Attempts {
			if attempt.K >= nextK {
				nextK = attempt.K + 1
			}
		}
		msgID := fmt.Sprintf("ask-%s-%d", ask.ID, nextK)
		attempt := docwriter.AskAttempt{K: nextK, MsgID: msgID, SentAt: time.Now().UTC()}
		ask.Via = "room"
		ask.Heard = heard
		if text != "" {
			ask.Question = oneLineText(text)
		}
		ask.Attempts = append(append([]docwriter.AskAttempt(nil), ask.Attempts...), attempt)
		if _, err := a.app.updateAsk(ctx, id, ask.ID, func(cur *docwriter.LiveAsk) error {
			cur.Via = ask.Via
			cur.Heard = ask.Heard
			cur.Question = ask.Question
			replaced := false
			for i := range cur.Attempts {
				if cur.Attempts[i].K == attempt.K {
					cur.Attempts[i] = attempt
					replaced = true
				}
			}
			if !replaced {
				cur.Attempts = append(cur.Attempts, attempt)
			}
			return nil
		}); err != nil {
			return failedAsk(ask, meetingroom.AskErrorModelError)
		}
		res, err := a.app.sessions.SendBound(ctx, sessionport.SendBoundRequest{
			DomainRef:       sessionport.DomainRef{RecordingID: id},
			Target:          sessionport.SessionRef{MachineID: state.Room.MachineID, SessionID: state.Room.SessionID},
			Mode:            sessionport.BoundModeRoom,
			ClientMessageID: msgID,
			Text:            text,
		})
		if err != nil || res.State != sessionport.BoundDeliverySent {
			return failedAsk(ask, meetingroom.AskErrorModelError)
		}
		// Wait for the room turn to settle, then read its real reply through
		// the narrow result port and write it back to the live log.
		return a.waitRoomTurn(ctx, id, ask, state, msgID)
	}
	out := a.answerAskFromMaterial(ctx, id, ask, state)
	if state.RoomMeeting && out.Via == "" {
		out.Via = "material"
	}
	return out
}

// waitRoomTurn polls the exact turn named by the persisted attempt. turn_pending is not an empty answer: the host
// keeps the Base/MsgID evidence while the turn runs, and the ask deadline remains the caller's context deadline.
func (a *recordingAPI) waitRoomTurn(ctx context.Context, id string, ask docwriter.LiveAsk, state *docwriter.RecordingState, msgID string) docwriter.LiveAsk {
	if state == nil || state.Room == nil || a.app.sessions == nil {
		return failedAsk(ask, meetingroom.AskErrorModelError)
	}
	poll := a.app.askLivePollOr()
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	for {
		res, err := a.app.sessions.ReadRoomTurn(ctx, sessionport.RoomTurnRequest{
			DomainRef:       sessionport.DomainRef{RecordingID: id},
			Target:          sessionport.SessionRef{MachineID: state.Room.MachineID, SessionID: state.Room.SessionID},
			ClientMessageID: msgID,
		})
		if !sessionport.IsRoomTurnPending(err) {
			return a.finishRoomAskResult(ctx, id, ask, state, res, err)
		}
		if ctx.Err() != nil {
			return failedAsk(ask, meetingroom.AskErrorModelTimeout)
		}
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return failedAsk(ask, meetingroom.AskErrorModelTimeout)
		case <-t.C:
		}
	}
}

// finishRoomAsk performs one result read. Production waiting uses waitRoomTurn, which retries turn_pending.
func (a *recordingAPI) finishRoomAsk(ctx context.Context, id string, ask docwriter.LiveAsk, state *docwriter.RecordingState, msgID string) docwriter.LiveAsk {
	if state == nil || state.Room == nil || a.app.sessions == nil {
		return failedAsk(ask, meetingroom.AskErrorNoAnswer)
	}
	res, err := a.app.sessions.ReadRoomTurn(ctx, sessionport.RoomTurnRequest{
		DomainRef:       sessionport.DomainRef{RecordingID: id},
		Target:          sessionport.SessionRef{MachineID: state.Room.MachineID, SessionID: state.Room.SessionID},
		ClientMessageID: msgID,
	})
	return a.finishRoomAskResult(ctx, id, ask, state, res, err)
}

func (a *recordingAPI) finishRoomAskResult(ctx context.Context, id string, ask docwriter.LiveAsk,
	state *docwriter.RecordingState, res sessionport.RoomTurnResult, err error) docwriter.LiveAsk {
	if err != nil {
		// Missing evidence, rebinding and unavailable host state fail closed with no_answer; never read the room's
		// latest assistant message or substitute meeting material for this turn.
		return failedAsk(ask, meetingroom.AskErrorNoAnswer)
	}
	if strings.TrimSpace(res.TurnError) != "" {
		if res.OwnerActionable && state != nil && state.Room != nil {
			if docs, ok := a.app.docs.(interface {
				MarkRoomStartFailed(context.Context, string, string, string, time.Time) (bool, error)
			}); ok && docs != nil {
				_, _ = docs.MarkRoomStartFailed(ctx, id, state.Room.MachineID, state.Room.SessionID,
					time.Now().UTC().Add(time.Minute))
			}
		}
		return failedAsk(ask, meetingroom.AskErrorModelError)
	}
	answer := livealgo.PlainAnswer(livealgo.StripMarkdown(res.Text))
	if answer == "" || ask.Captions && strings.Trim(strings.TrimSpace(answer), " .。") == roomNoAnswer {
		return failedAsk(ask, meetingroom.AskErrorNoAnswer)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ask.State, ask.Answer, ask.Error = "answered", answer, ""
	ask.Sources = make([]docwriter.AskSource, 0, len(res.Sources))
	for _, src := range res.Sources {
		ask.Sources = append(ask.Sources, docwriter.AskSource{Kind: src.Kind, ID: src.ID, Name: src.Name, When: src.When})
	}
	ask.AnsweredAt = &now
	if ask.Via == "" {
		ask.Via = "room"
	}
	return ask
}

const roomNoAnswer = "NO_ANSWER"

func (a *recordingAPI) answerAskFromMaterial(ctx context.Context, id string, ask docwriter.LiveAsk, state *docwriter.RecordingState) docwriter.LiveAsk {
	failed := func(why string) docwriter.LiveAsk {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			why = meetingroom.AskErrorModelTimeout
		}
		return failedAsk(ask, why)
	}
	live, err := a.app.readLiveDoc(ctx, id)
	if err != nil {
		return failedAsk(ask, meetingroom.AskErrorModelError)
	}
	question := ask.Question
	var heard []docwriter.LiveSegment
	if ask.QuestionSource == "heard" {
		_, h, err := a.awaitHeard(ctx, id, ask)
		if err != nil {
			return failedAsk(ask, meetingroom.AskErrorModelError)
		}
		if len(h) == 0 {
			return failedAsk(ask, meetingroom.AskErrorNothingHeard)
		}
		heard = h
		texts := make([]string, len(h))
		for i, sg := range h {
			texts[i] = oneLineText(sg.Text)
		}
		question = strings.Join(texts, " ")
	}
	in := meetingprompts.InputData{
		Title: oneLineText(meetingName(state.Meta, a.app.zone)), Language: oneLineText(state.Meta.Language),
		EarlierAvailable: false, Question: oneLineText(question),
	}
	if c := state.Meta.Calendar; c != nil {
		in.Calendar = &meetingprompts.Calendar{Title: oneLineText(c.Title), Location: oneLineText(c.Location)}
		for _, at := range c.Attendees {
			if at = oneLineText(at); at != "" {
				in.Calendar.Attendees = append(in.Calendar.Attendees, at)
			}
		}
	}
	latestLines := livealgo.LatestLines(liveSegmentsOf(live), materialLiveRunes)
	for _, sg := range latestLines {
		in.Lines = append(in.Lines, meetingprompts.Line{At: livealgo.MeetingClock(sg.Start), Text: oneLineText(sg.Text)})
	}
	if photos, err := a.app.meetingPhotos(ctx, id); err == nil {
		in.Photos = askMaterialPhotos(photos)
	}
	for _, q := range live.Asks {
		if q.State == "answered" && !strings.EqualFold(q.ID, ask.ID) {
			in.Asks = append(in.Asks, meetingprompts.QA{Question: oneLineText(q.Question), Answer: oneLineText(q.Answer)})
		}
	}
	if ask.QuestionSource == "heard" {
		if ask.At != nil {
			in.HeardAt = livealgo.MeetingClock(*ask.At)
		}
		for _, sg := range heard {
			in.Heard = append(in.Heard, meetingprompts.Line{At: livealgo.MeetingClock(sg.Start), Text: oneLineText(sg.Text)})
		}
	}
	system := meetingprompts.RenderSystem(meetingprompts.SystemData{
		Owner: cmp.Or(a.app.ownerName, "Owner"), Assistant: "Persona",
		Today:    time.Now().In(a.app.zoneOr()).Format("2006-01-02 (Monday)"),
		Language: ask.Lang, EarlierAvailable: false, Captions: ask.Captions,
	})
	user := meetingprompts.RenderInput(in)
	if a.app.sessions == nil {
		return failed(meetingroom.AskErrorModelUnavailable)
	}
	tctx, cancel := context.WithTimeout(ctx, a.app.askTimeoutOr())
	defer cancel()
	res, err := a.app.sessions.AssignedModel(tctx, sessionport.ModelSlotAnswer, sessionport.ModelCompleteInput{
		System:    system,
		Messages:  []sessionport.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens: 1024,
	})
	if err != nil {
		msg := strings.ToLower(err.Error())
		switch {
		case errors.Is(tctx.Err(), context.DeadlineExceeded):
			return failed(meetingroom.AskErrorModelTimeout)
		case strings.Contains(msg, "unavailable"), strings.Contains(msg, "paused"), strings.Contains(msg, "503"):
			return failed(meetingroom.AskErrorModelUnavailable)
		default:
			return failed(meetingroom.AskErrorModelError)
		}
	}
	raw := res.JSON
	if len(raw) == 0 {
		raw = []byte(res.Text)
	}
	var out struct {
		Question string            `json:"question"`
		Answer   string            `json:"answer"`
		Sources  []json.RawMessage `json:"sources"`
	}
	if err := decodeModelJSON(raw, &out); err != nil {
		return failed(meetingroom.AskErrorModelError)
	}
	answer := livealgo.PlainAnswer(out.Answer)
	if answer == "" && ask.Captions {
		return failed(meetingroom.AskErrorNoAnswer)
	}
	if answer == "" {
		return failed(meetingroom.AskErrorModelError)
	}
	if ask.QuestionSource == "heard" {
		ask.Question = cutRunesText(oneLineText(out.Question), maxAskQuestionRunes)
		if ask.Question == "" && len(heard) > 0 {
			ask.Question = cutRunesText(heard[len(heard)-1].Text, maxAskQuestionRunes)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	ask.State, ask.Answer, ask.Error = "answered", answer, ""
	ask.Sources = []docwriter.AskSource{}
	ask.AnsweredAt = &now
	return ask
}

func decodeModelJSON(raw []byte, out any) error {
	s := strings.TrimSpace(string(raw))
	if i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); i >= 0 && j > i {
		s = s[i : j+1]
	}
	return json.Unmarshal([]byte(s), out)
}

func cutRunesText(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}

func (a *runtimeApp) zoneOr() *time.Location {
	if a != nil && a.zone != nil {
		return a.zone
	}
	return time.UTC
}

// ---- Just me / follow-up / handoff ----

func meetingCalendarTitle(meta *docwriter.Meta) string {
	if meta == nil {
		return ""
	}
	if meta.Calendar != nil && meta.Calendar.Title != "" {
		return meta.Calendar.Title
	}
	if meta.Meeting != nil {
		return meta.Meeting.Name
	}
	return ""
}

func meetingName(meta *docwriter.Meta, loc *time.Location) string {
	if meta == nil {
		return ""
	}
	return meetingroom.FeedMeetingName(meta.Title, meetingCalendarTitle(meta), meta.Name)
}

func timeInMeeting(meta *docwriter.Meta, now time.Time) string {
	if meta == nil {
		return "0:00"
	}
	return livealgo.MeetingClock(now.Sub(meta.StartedAt).Seconds())
}

func toMeetingImages(imgs []meetingroom.Image) []meetingroom.Image { return imgs }

// recordTranscriptLines renders the recording's transcript of record (device
// segments merged with hub_segments.json in hub mode) as [m:ss] lines without
// Persona's echo.
func recordTranscriptLines(segs []docwriter.Segment) []string {
	var lines []string
	for _, sg := range segs {
		if sg.Text != "" && !sg.Echo {
			lines = append(lines, "["+livealgo.MeetingClock(sg.Start)+"] "+oneLineText(sg.Text))
		}
	}
	return lines
}

// askMaterialPhotos budgets the listed photos for the answer prompt the legacy
// way: the latest photos with words, at most 8000 runes of caption, OCR text
// and room note all together, oldest first.
func askMaterialPhotos(photos []materialalgo.Photo) []meetingprompts.Photo {
	algo := make([]livealgo.Photo, len(photos))
	for i, p := range photos {
		algo[i] = livealgo.Photo{N: p.N, At: p.At, Caption: p.Caption, Text: p.Text, Note: p.Note}
	}
	latest := livealgo.LatestPhotos(algo, materialPhotoRunes)
	out := make([]meetingprompts.Photo, 0, len(latest))
	for _, p := range latest {
		out = append(out, meetingprompts.Photo{
			N: p.N, At: livealgo.MeetingClock(p.At),
			Caption: oneLineText(p.Caption), Text: oneLineText(p.Text), Note: oneLineText(p.Note),
		})
	}
	return out
}

// followupPhotosText renders the listed photos' caption, recognized text and
// room note for the follow-up seed within the legacy 20000-rune text budget.
func followupPhotosText(photos []materialalgo.Photo) string {
	const budgetMost = 20000
	var b strings.Builder
	budget := budgetMost
	for _, p := range photos {
		if budget <= 0 {
			break
		}
		caption := oneLineText(p.Caption)
		text := oneLineText(p.Text)
		note := oneLineText(p.Note)
		if caption == "" && text == "" && note == "" {
			continue
		}
		if n := utf8.RuneCountInString(text); n > budget {
			text = cutRunesText(text, budget)
			budget = 0
		} else {
			budget -= n
		}
		var parts []string
		if caption != "" {
			parts = append(parts, "caption: "+caption)
		}
		if text != "" {
			parts = append(parts, "text: "+text)
		}
		if note != "" {
			parts = append(parts, "note: "+note)
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "photo %d at %s: %s", p.N, livealgo.MeetingClock(p.At), strings.Join(parts, " · "))
	}
	return b.String()
}

const materialPhotoRunes = 8000
const materialLiveRunes = 12000

func writeSendError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	code := ""
	notDelivered := false
	var de interface {
		Error() string
		Code() string
		NotDelivered() bool
	}
	if errors.As(err, &de) {
		code, notDelivered = de.Code(), de.NotDelivered()
	}
	var se *sessionport.Error
	if errors.As(err, &se) {
		code = se.Code()
		switch se.Status() {
		case 400, 403, 404, 422:
			notDelivered = true
		case 503:
			notDelivered = true
		}
	}
	switch {
	case code == "bad_request" || code == "invalid_request" || code == "invalid_mode" || code == "owner_action_required" || code == "owner_action_invalid" || code == "forbidden":
		writeAPIError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, meetingroom.ErrNoDevice) || code == "machine_offline" || code == "unavailable" || code == "unsupported":
		writeAPIError(w, http.StatusServiceUnavailable, "machine_offline", err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeAPIError(w, http.StatusBadGateway, "upstream_failed", err.Error())
	case !notDelivered && code == "unknown":
		writeAPIError(w, http.StatusBadGateway, "upstream_failed", err.Error())
	default:
		writeAPIError(w, http.StatusBadGateway, "upstream_failed", err.Error())
	}
}

func (a *recordingAPI) handleJustMe(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxMeetingSendBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	msg, err := meetingroom.ParseMeetingMessage(raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if state.Meta == nil || state.Meta.Kind != "meeting" {
		writeAPIError(w, http.StatusConflict, "not_meeting", "this recording is not a meeting")
		return
	}
	if !state.Meta.EndedAt.IsZero() || state.Meta.Stopped() {
		writeAPIError(w, http.StatusConflict, "meeting_ended", "the meeting has ended")
		return
	}
	imgs := make([]meetingroom.Image, len(msg.Images))
	for i, img := range msg.Images {
		imgs[i] = meetingroom.Image{Mime: img.Mime, Data: img.Data}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	res, err := a.app.rooms.JustMeSend(ctx, meetingroom.JustMeInput{
		MeetingID: id, Title: meetingName(state.Meta, a.app.zoneOr()), Calendar: oneLineText(meetingCalendarTitle(state.Meta)),
		At: timeInMeeting(state.Meta, time.Now()), Text: msg.Text, Images: imgs, ClientID: msg.ID,
	})
	if err != nil {
		writeSendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation":  map[string]string{"machine_id": res.Machine, "session_id": res.Session},
		"client_msg_id": res.ClientMsgID,
	})
}

func (a *recordingAPI) handleFollowup(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxMeetingSendBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	msg, err := meetingroom.ParseMeetingMessage(raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if state.Meta == nil {
		writeMeetingRouteError(w, docwriter.ErrNotFound)
		return
	}
	in := livealgo.MeetingRunningInput{
		Trimmed: state.Meta.Trimmed(), EndedAtSet: !state.Meta.EndedAt.IsZero(), Updated: state.Meta.Updated,
	}
	if state.Room != nil {
		in.RoomPresent = true
		in.RoomState = livealgo.RoomState(state.Room.State)
	}
	if livealgo.MeetingRunning(in, time.Now()) {
		writeAPIError(w, http.StatusConflict, "meeting_running", "the meeting is still running")
		return
	}
	minutesText := ""
	hasMinutes := false
	if a.app.summaries != nil {
		if doc, err := a.app.summaries.ReadMinutes(r.Context(), id); err == nil && doc != nil {
			hasMinutes = true
			minutesText = strings.TrimSpace(doc.Markdown)
		}
	}
	segments, _ := a.app.transcriptOfRecord(r.Context(), id)
	lines := recordTranscriptLines(segments)
	hasRecordText := !state.Meta.Trimmed() && (len(lines) > 0 || state.Meta.Chars > 0)
	if !hasRecordText && !hasMinutes {
		writeAPIError(w, http.StatusConflict, "no_material", "this recording has no material for a follow-up")
		return
	}
	live, _ := a.app.readLiveDoc(r.Context(), id)
	fin := meetingroom.FollowupInput{
		MeetingID: id, RecordingID: id, MessageID: msg.ID, Text: msg.Text,
		Title: meetingName(state.Meta, a.app.zoneOr()), Calendar: oneLineText(meetingCalendarTitle(state.Meta)),
		Started: state.Meta.StartedAt, Minutes: minutesText, HasMinutes: hasMinutes,
		Trimmed: state.Meta.Trimmed(),
	}
	for _, img := range msg.Images {
		fin.Images = append(fin.Images, meetingroom.Image{Mime: img.Mime, Data: img.Data})
	}
	if state.Private != nil {
		fin.PrivateSet, fin.Private = true, *state.Private
	}
	for _, t := range live.Topics {
		fin.Topics = append(fin.Topics, oneLineText(t.Title))
	}
	for _, h := range live.Highlights {
		fin.Highlights = append(fin.Highlights, oneLineText(h.Text))
	}
	for _, ask := range live.Asks {
		if ask.State == "answered" {
			q := ask.Question
			if q == "" && len(ask.Heard) > 0 {
				q = ask.Heard[len(ask.Heard)-1].Text
			}
			fin.AnsweredQA = append(fin.AnsweredQA, oneLineText(q)+" — "+oneLineText(ask.Answer))
		}
	}
	fin.Transcript = strings.Join(lines, "\n")
	if photos, err := a.app.meetingPhotos(r.Context(), id); err == nil {
		fin.PhotosText = followupPhotosText(photos)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	res, err := a.app.rooms.SendFollowup(ctx, fin)
	if err != nil {
		writeSendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"followup":      map[string]string{"machine_id": res.Machine, "session_id": res.Session},
		"created":       res.Created,
		"client_msg_id": "followup-" + msg.ID,
	})
}

type handoffWire struct {
	MachineID  string `json:"machine_id"`
	SessionID  string `json:"session_id"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	Transcript bool   `json:"transcript"`
}

func randomHandoffID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "hnd_" + hex.EncodeToString(b[:])
}

// handoffRecordWire mirrors docwriter.HandoffRecord JSON for responses.
type handoffRecordWire struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	MachineID  string    `json:"machine_id"`
	SessionID  string    `json:"session_id"`
	Title      string    `json:"title"`
	Transcript bool      `json:"transcript"`
	State      string    `json:"state"`
	Problem    string    `json:"problem,omitempty"`
}

func (a *recordingAPI) handleHandoff(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxHandoffBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	var in handoffWire
	if err := json.Unmarshal(raw, &in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "bad_json")
		return
	}
	parsed, perr := meetingroom.ParseHandoff(meetingroom.HandoffInput{
		Machine: in.MachineID, Session: in.SessionID, Title: in.Title, Text: in.Text, Transcript: in.Transcript,
	})
	if perr != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "handoff request is invalid")
		return
	}
	if state.Meta == nil {
		writeMeetingRouteError(w, docwriter.ErrNotFound)
		return
	}
	runIn := livealgo.MeetingRunningInput{
		Trimmed: state.Meta.Trimmed(), EndedAtSet: !state.Meta.EndedAt.IsZero(), Updated: state.Meta.Updated,
	}
	if state.Room != nil {
		runIn.RoomPresent = true
		runIn.RoomState = livealgo.RoomState(state.Room.State)
	}
	if livealgo.MeetingRunning(runIn, time.Now()) {
		writeAPIError(w, http.StatusConflict, "meeting_running", "the meeting is still running")
		return
	}
	minutesText := ""
	hasMinutes := false
	if a.app.summaries != nil {
		if doc, err := a.app.summaries.ReadMinutes(r.Context(), id); err == nil && doc != nil {
			hasMinutes = true
			minutesText = strings.TrimSpace(doc.Markdown)
		}
	}
	segments, _ := a.app.transcriptOfRecord(r.Context(), id)
	lines := recordTranscriptLines(segments)
	hasRecordText := !state.Meta.Trimmed() && (len(lines) > 0 || state.Meta.Chars > 0)
	transcript := in.Transcript && hasRecordText
	if !hasMinutes && !transcript {
		writeAPIError(w, http.StatusConflict, "no_material", "this recording has no material to hand off")
		return
	}
	textView := meetingroom.HandoffText{
		Title:   meetingName(state.Meta, a.app.zoneOr()),
		Started: state.Meta.StartedAt.In(a.app.zoneOr()).Format("2006-01-02 15:04 MST"),
		Text:    parsed.Text, Calendar: oneLineText(meetingCalendarTitle(state.Meta)), Minutes: minutesText,
	}
	if transcript {
		textView.Transcript, textView.Cut = livealgo.CutMiddle(strings.Join(lines, "\n"), 40000)
	}
	message := meetingroom.BuildHandoffText(textView)
	now := time.Now().UTC()
	handoffID := randomHandoffID()
	ownerRef := strings.TrimSpace(r.Header.Get("X-Persona-Recording-Owner-Action"))
	msgID := "handoff-" + handoffID
	if ownerRef != "" {
		msgID = "handoff-" + ownerRef
	}
	rec := docwriter.HandoffRecord{
		ID: handoffID, At: now, MachineID: parsed.Machine, SessionID: parsed.Session,
		Title: parsed.Title, Transcript: transcript, State: "sent",
	}
	if a.app.sessions == nil {
		rec.State, rec.Problem = "failed", "unavailable"
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		res, err := a.app.sessions.SendBound(ctx, sessionport.SendBoundRequest{
			DomainRef:       sessionport.DomainRef{RecordingID: id},
			Target:          sessionport.SessionRef{MachineID: parsed.Machine, SessionID: parsed.Session},
			Mode:            sessionport.BoundModeAgent,
			ClientMessageID: msgID,
			Text:            message,
			OwnerActionRef:  ownerRef,
		})
		cancel()
		if err != nil {
			rec.State, rec.Problem = "failed", handoffProblemFromError(err)
		} else {
			switch res.State {
			case sessionport.BoundDeliverySent:
			case sessionport.BoundDeliveryNotSent:
				rec.State, rec.Problem = "failed", "send_failed"
			default:
				// Unknown: never retried automatically.
				rec.State, rec.Problem = "failed", "send_failed"
			}
		}
	}
	if _, err := a.app.appendHandoff(r.Context(), id, rec); err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"handoff": handoffRecordWire{
		ID: rec.ID, At: rec.At, MachineID: rec.MachineID, SessionID: rec.SessionID,
		Title: rec.Title, Transcript: rec.Transcript, State: rec.State, Problem: rec.Problem,
	}})
}

func handoffProblemFromError(err error) string {
	var se *sessionport.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case "owner_action_required", "owner_action_invalid", "forbidden":
			return "not_allowed"
		case "unsupported", "invalid_mode":
			return "unavailable"
		}
		switch se.Status() {
		case 400, 403, 404, 409, 422:
			return "not_allowed"
		case 503:
			return "unavailable"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "send_failed"
	}
	return "send_failed"
}

// ---- keep / stop / attendance ----

func (a *recordingAPI) handleKeep(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	raw, ok := readRawBody(w, r, maxKeepBody)
	if !ok {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(raw, &body) != nil || (body.Reason != meetingroom.ReminderQuiet && body.Reason != meetingroom.ReminderLong) {
		writeAPIError(w, http.StatusBadRequest, "bad_reminder", "reason must be quiet or long")
		return
	}
	kept := false
	meta := state.Meta
	if a.app.rooms != nil && meta != nil && !meta.Complete && meta.EndedAt.IsZero() && !meta.Stopped() && !meta.Trimmed() &&
		state.AttendanceRole != "off" {
		in := a.app.guardInput(r.Context(), id, state)
		kept = a.app.rooms.KeepGuard(id, body.Reason, time.Now(), a.app.guardKeepOr(), in.EdgeSeconds)
	}
	writeJSON(w, http.StatusOK, struct {
		Kept bool `json:"kept"`
	}{Kept: kept})
}

func (a *recordingAPI) handleStop(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	meta := state.Meta
	if meta == nil {
		writeMeetingRouteError(w, docwriter.ErrNotFound)
		return
	}
	if meta.Complete || !meta.EndedAt.IsZero() || meta.Stopped() {
		writeJSON(w, http.StatusOK, struct {
			State string `json:"state"`
		}{State: "ended"})
		return
	}
	if meta.Kind != "meeting" && !meta.MinutesAsked {
		writeAPIError(w, http.StatusConflict, "not_meeting", "this recording is not a meeting")
		return
	}
	now := time.Now().UTC()
	out, err := a.app.rooms.StopMeeting(r.Context(), id, meetingroom.StopOptions{At: &now})
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	// A stop from any client immediately closes an already-connected phone
	// audio socket so no PCM or live-transcription feed continues after stop.
	a.app.stopPhoneAudio(id, "recording_stopped")
	if out.State == meetingroom.StopEnded {
		a.app.afterMeetingEnded(id)
		writeJSON(w, http.StatusOK, struct {
			State string `json:"state"`
		}{State: "ended"})
		return
	}
	a.scheduleStopGrace(id)
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{State: string(out.State)})
}

// scheduleStopGrace ends a recording whose recorder was told to stop once the
// grace window expires, then wakes minutes and the final pass.
func (a *recordingAPI) scheduleStopGrace(id string) {
	release := a.app.gate.admitFollowUp()
	go func() {
		defer release()
		t := time.NewTimer(a.app.stopGraceOr())
		defer t.Stop()
		<-t.C
		a.endAfterGrace(id)
	}()
}

func (a *recordingAPI) endAfterGrace(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, err := a.app.recordingState(ctx, id)
	if err == nil && state != nil && state.Meta != nil {
		if state.Meta.Complete || !state.Meta.EndedAt.IsZero() || state.Meta.Stopped() {
			return
		}
	}
	now := time.Now().UTC()
	if _, err := a.app.rooms.EndMeeting(ctx, id, meetingroom.StopOptions{At: &now}); err != nil {
		return
	}
	a.app.afterMeetingEnded(id)
}

func (a *recordingAPI) handleAttendance(w http.ResponseWriter, r *http.Request) {
	if !requireFullCaller(w, r) {
		return
	}
	var in attendanceRequest
	if !decodeRecordingJSON(w, r, &in, 1<<10) {
		return
	}
	attendance := strings.ToLower(strings.TrimSpace(in.Attendance))
	if attendance != "participant" && attendance != "listener" {
		writeAPIError(w, http.StatusBadRequest, "bad_attendance", "attendance must be participant or listener")
		return
	}
	id := r.PathValue("id")
	state, err := a.app.recordingState(r.Context(), id)
	if err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	meta := state.Meta
	if meta == nil || !(meta.Kind == "meeting" || meta.MinutesAsked) {
		writeAPIError(w, http.StatusConflict, "not_meeting", "this recording is not a meeting")
		return
	}
	if meta.Complete || !meta.EndedAt.IsZero() || meta.Stopped() {
		writeAPIError(w, http.StatusConflict, "transcription_final", "the final pass has started")
		return
	}
	if state.Room == nil || state.Room.Attendance == "" || state.Room.Attendance == "off" {
		writeAPIError(w, http.StatusConflict, "not_attending", "Persona does not attend this recording")
		return
	}
	if err := a.app.docs.SetAttendance(r.Context(), id, attendance); err != nil {
		writeMeetingRouteError(w, err)
		return
	}
	revs := map[string]int64{}
	if st, err := a.app.recordingState(r.Context(), id); err == nil && st != nil && st.Revs != nil {
		if rv, ok := st.Revs["room"]; ok {
			revs["room"] = rv
		}
	}
	a.app.publishLiveEvent(id, []string{"room"}, revs)
	writeJSON(w, http.StatusOK, struct {
		Attendance string `json:"attendance"`
		CanSpeak   bool   `json:"can_speak"`
	}{Attendance: attendance, CanSpeak: false})
}

func (a *runtimeApp) afterMeetingEnded(id string) {
	if a == nil {
		return
	}
	if a.background != nil {
		a.background.wakeUp()
	}
	if a.final != nil {
		a.final.kick()
	}
	if a.rooms != nil {
		a.rooms.MarkGuardStopped(id)
	}
}

// captionAsk handles a meeting bot's caption question: it enters the same
// persisted ask state machine as a phone ask with Captions=true, and answers
// asynchronously through the material model.
func (a *runtimeApp) captionAsk(ctx context.Context, id, askID string, at float64) (json.RawMessage, error) {
	if a == nil || a.docs == nil || a.sessions == nil {
		return nil, errHostCapability
	}
	state, err := a.recordingState(ctx, id)
	if err != nil {
		return nil, err
	}
	api := &recordingAPI{app: a}
	req := askBody{ID: strings.ToLower(strings.TrimSpace(askID)), At: &at, Captions: true}
	ask, done, err := api.askStart(ctx, id, state, req, "")
	if err != nil {
		return nil, err
	}
	if done != nil {
		t := time.NewTimer(a.askTimeoutOr())
		select {
		case <-done:
		case <-ctx.Done():
		case <-t.C:
		}
		t.Stop()
		if live, lerr := a.readLiveDoc(ctx, id); lerr == nil {
			if now := findLiveAsk(live.Asks, ask.ID); now != nil {
				ask = *now
			}
		}
	}
	return json.Marshal(ask)
}
