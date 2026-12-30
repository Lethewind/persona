package codexqueue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Thread is the persistent queue of one thread on the app-server that runs it.
type Thread struct {
	call QueueCall
	id   string
}

// NewThread is thread id's queue, reached through its app-server's call.
func NewThread(call QueueCall, id string) Thread { return Thread{call: call, id: id} }

type codexQueueSubmissionParams struct {
	ThreadID           string `json:"threadId"`
	QueuedSubmissionID string `json:"queuedSubmissionId"`
}

type codexSendNowSteerParams struct {
	ThreadID       string           `json:"threadId"`
	ExpectedTurnID string           `json:"expectedTurnId"`
	Input          []steerTextInput `json:"input"`
}

// steerTextInput is one text element of a turn/steer's input.
type steerTextInput struct{ text string }

func (s steerTextInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type         string     `json:"type"`
		Text         string     `json:"text"`
		TextElements []struct{} `json:"text_elements"`
	}{Type: "text", Text: s.text, TextElements: []struct{}{}})
}

// List reads every page of the queue.
func (t Thread) List(ctx context.Context) ([]Entry, error) {
	entries, err := ListAll(ctx, t.call, t.id)
	if errors.Is(err, ErrQueueTooManyPages) {
		return nil, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.")
	}
	return entries, said(err)
}

// Snapshot reads all the texts and client IDs under a single timeout.
func (t Thread) Snapshot(ctx context.Context) ([]string, []string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	entries, err := t.List(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	texts, ids := ExtractSnapshot(entries)
	return texts, ids, Revision(t.id, entries), ctx.Err()
}

// Revision covers the ordered persistent IDs. A hidden first item, missing
// ID or repeated ID cannot grant a Send now target.
func Revision(thread string, entries []Entry) string {
	if len(entries) == 0 || !Listed(entries[0].Text()) {
		return ""
	}
	ids := []string{thread}
	seen := make(map[string]bool)
	for _, e := range entries {
		if !e.HasID() || seen[e.ID()] {
			return ""
		}
		seen[e.ID()] = true
		ids = append(ids, e.ID())
	}
	raw, _ := json.Marshal(ids)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Steer acts only on the first submission of the clicked revision. Record
// consumption before deletion, then return the verified remaining entries.
func (t Thread) Steer(ctx context.Context, revision, turn string, took func(clientID string)) ([]Entry, error) {
	entry, _, err := t.pick(ctx, revision, planSteer)
	if err != nil {
		return nil, err
	}
	input := []steerTextInput{{text: entry.Text()}}
	if err := t.call(ctx, "turn/steer", codexSendNowSteerParams{ThreadID: t.id, ExpectedTurnID: turn, Input: input}, nil); err != nil {
		return nil, said(err)
	}
	took(entry.ClientMsgID())
	if err := t.call(ctx, "thread/queue/delete", codexQueueSubmissionParams{t.id, entry.ID()}, nil); err != nil {
		return nil, notRemoved(said(err))
	}
	after, err := t.List(ctx)
	if err != nil {
		return nil, notRemoved(err)
	}
	if slices.ContainsFunc(after, func(e Entry) bool { return e.ID() == entry.ID() }) {
		return nil, notRemoved(nil)
	}
	return after, nil
}

// Start resumes the displayed head by persistent ID after an interruption.
func (t Thread) Start(ctx context.Context, revision string, took func(clientID, turn string)) ([]Entry, error) {
	entry, before, err := t.pick(ctx, revision, PlanCodexQueuedStart[Entry])
	if err != nil {
		return nil, err
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := t.call(ctx, "thread/queue/start", codexQueueSubmissionParams{t.id, entry.ID()}, &started); err != nil {
		var rejected *nodekit.CodexError
		if errors.As(err, &rejected) {
			return nil, refusal("send_now_unsupported", rejected.Message)
		}
		return nil, err
	}
	took(entry.ClientMsgID(), started.Turn.ID)
	after, err := t.List(ctx)
	if err != nil {
		after = slices.DeleteFunc(before, func(e Entry) bool { return e.ID() == entry.ID() })
	}
	return after, nil
}

// planSteer is PlanCodexQueuedNow for a steer that carries the entry's words alone: one that also has a picture is
// refused even when a second entry reads the same.
func planSteer(want string, entries []Entry) (Entry, *rpc.Error) {
	for _, e := range entries {
		if e.HasID() && !e.TextOnly() && codexQueueTextMatches(want, e.Text()) {
			return PlanCodexQueuedNow(want, []Entry{e})
		}
	}
	return PlanCodexQueuedNow(want, entries)
}

func (t Thread) pick(ctx context.Context, revision string, plan func(string, []Entry) (Entry, *rpc.Error)) (Entry, []Entry, error) {
	entries, err := t.List(ctx)
	if err != nil {
		return Entry{}, nil, refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error())
	}
	if len(entries) == 0 {
		return Entry{}, nil, refusal("nothing_queued", "Nothing is queued for the Codex conversation any more.")
	}
	if revision == "" || revision != Revision(t.id, entries) {
		return Entry{}, nil, refusal("send_now_unrecognized", "The displayed Codex queue changed. Refresh it and try again.")
	}
	entry, no := plan(entries[0].Text(), entries)
	if no != nil {
		return Entry{}, nil, refusal(no.Code, no.Message)
	}
	return entry, entries, nil
}

// Edit takes one entry off a queue the client showed as shown.
type Edit struct {
	shown, left []string
	target      int
}

// PlanEdit reads which entry goes: keep lists the places of shown that stay, in order. An edit removes exactly one and
// moves none.
func PlanEdit(keep []int, shown []string) (Edit, error) {
	if keep == nil || len(shown) == 0 || len(keep) != len(shown)-1 {
		return Edit{}, refusal("queue_edit_unsupported", "Codex queue edits require a current queue and one selected message.")
	}
	e := Edit{shown: shown, target: len(keep)}
	for i, index := range keep {
		if index == i+1 && e.target == len(keep) {
			e.target = i
		}
		if (i < e.target && index != i) || (i >= e.target && index != i+1) {
			return Edit{}, refusal("queue_edit_unsupported", "Codex queue edits cannot reorder messages.")
		}
		e.left = append(e.left, shown[index])
	}
	return e, nil
}

// Left is the texts that stay queued.
func (e Edit) Left() []string { return e.left }

// Find is the entry e takes off t, while the queue still is what the client showed and the entry is plain text that no
// other one repeats.
func (e Edit) Find(ctx context.Context, t Thread) (Entry, error) {
	entries, err := t.List(ctx)
	if err != nil {
		return Entry{}, err
	}
	if len(entries) != len(e.shown) {
		return Entry{}, queueChanged()
	}
	entry := entries[e.target]
	for i, queued := range entries {
		if queued.Text() != e.shown[i] || (i != e.target && queued.Text() == entry.Text()) {
			return Entry{}, queueChanged()
		}
	}
	if !entry.HasID() || entry.Text() == "" || !entry.TextOnly() {
		return Entry{}, refusal("queue_edit_unsupported", "This Codex queue entry cannot be safely withdrawn as text.")
	}
	return entry, nil
}

// Delete takes entry off the queue. The queue has changed when Codex says it deleted nothing.
func (t Thread) Delete(ctx context.Context, entry Entry) error {
	var result struct {
		Deleted bool `json:"deleted"`
	}
	if err := t.call(ctx, "thread/queue/delete", codexQueueSubmissionParams{t.id, entry.ID()}, &result); err != nil {
		return said(err)
	}
	if !result.Deleted {
		return queueChanged()
	}
	return nil
}

func queueChanged() error {
	return refusal("queue_changed", "The Codex queue changed. Refresh it and try again.")
}

// notRemoved is the answer once the turn has the message and its entry may still be queued.
func notRemoved(cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

// said is the app-server's refusal in its own words, without the code the connection prints around them.
func said(err error) error {
	var rejected *nodekit.CodexError
	if errors.As(err, &rejected) {
		return errors.New(rejected.Message)
	}
	return err
}

func refusal(code, message string) error {
	return &rpc.Error{Code: code, Message: message, Data: json.RawMessage(`{"delivered":"` + sessionexec.DeliveredNone + `"}`)}
}
