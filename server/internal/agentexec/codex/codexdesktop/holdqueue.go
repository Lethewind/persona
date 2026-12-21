// Package codexdesktop owns the node-free Codex Desktop / native-queue driver
// body: the per-thread hold state machine, typed app-server payloads, queue
// planning and projection, IPC framing, and the Desktop App state/effort
// projections. The node package wires this engine to its live Node through the
// Host port.
//
//persona:layer library
package codexdesktop

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Hold timing defaults. Tests lower the poll/grace values through the exported
// variables so the state machine stays deterministic and fast.
var (
	// HoldPoll is how often a waiting message looks whether its turn ended.
	HoldPoll = time.Second
	// HoldMax is how long a message waits for a turn to end before it is dropped.
	HoldMax = 12 * time.Hour
	// StartGrace is how long a turn the node started counts as running while the
	// App has written nothing of it.
	StartGrace = 20 * time.Second
)

// Source identifies one Codex App thread on one home directory. Path is the
// rollout file when known (empty for history-db-only chats). Its fields stay
// unexported; NewSource builds it for the node bridge and the accessors let a
// Host implementation read the coordinates.
type Source struct {
	home   string
	thread string
	path   string
}

// NewSource builds a thread source.
func NewSource(home, thread, path string) Source {
	return Source{home: home, thread: thread, path: path}
}

// Home is the Codex home directory.
func (s Source) Home() string { return s.home }

// Thread is the Codex thread id.
func (s Source) Thread() string { return s.thread }

// Path is the rollout file path (empty for history-db-only chats).
func (s Source) Path() string { return s.path }

// Key is the map key for a source: home and thread are enough.
func (s Source) Key() string { return s.home + "\x00" + s.thread }

// Message is one outbound message held for a busy App thread.
type Message struct {
	onceID   assistantwire.RelayOnceID
	text     string
	paths    []string // pictures saved on this computer
	clientID string   // stable clientUserMessageId across held/native-queue fallback
	lang     i18n.Lang
}

// NewMessage builds an outbound message for the node bridge.
func NewMessage(onceID assistantwire.RelayOnceID, text string, paths []string, clientID string, lang i18n.Lang) Message {
	return Message{onceID: onceID, text: text, paths: paths, clientID: clientID, lang: lang}
}

// Thread is the engine's side of one App thread: what waits for its turn to end
// and the last turn it started.
type Thread struct {
	send      sync.Mutex // one decision and start at a time for the thread
	src       Source
	held      []Message
	waiting   bool // a goroutine delivers held once the turn ends
	startedAt time.Time
	startMark string
}

// RecentlyStartedAt is the pure timing predicate for a turn the node started
// moments ago: same turn mark inside the start grace.
func RecentlyStartedAt(startedAt time.Time, startMark, mark string, now time.Time, grace time.Duration) bool {
	return !startedAt.IsZero() && now.Sub(startedAt) < grace && mark == startMark
}

// CoalesceAppend appends m unless it carries a non-empty OnceID already present
// in held. It returns the resulting slice and duplicated=true for a retry of the
// same relay delivery.
func CoalesceAppend(held []Message, m Message) (next []Message, duplicated bool) {
	if m.onceID != "" {
		for _, h := range held {
			if h.onceID == m.onceID {
				return held, true
			}
		}
	}
	return append(held, m), false
}

// Held returns the currently coalesced messages waiting for the turn to end.
func (t *Thread) Held() []Message { return t.held }

// SeedHeld replaces the held batch and waiting flag. The node adapter uses it
// to restore a held thread in its white-box delivery tests; production pushes
// through SendOrHold.
func (t *Thread) SeedHeld(msgs []Message, waiting bool) {
	t.send.Lock()
	t.held, t.waiting = msgs, waiting
	t.send.Unlock()
}

// HasOnceID reports whether the held batch already contains onceID (coalescing
// a retried send of the same relay delivery).
func (t *Thread) HasOnceID(onceID assistantwire.RelayOnceID) bool {
	if onceID == "" {
		return false
	}
	for _, m := range t.held {
		if m.onceID == onceID {
			return true
		}
	}
	return false
}

// HoldQueue is the process-wide set of per-thread hold states.
type HoldQueue struct {
	mu sync.Mutex
	m  map[string]*Thread
}

// NewHoldQueue constructs an empty queue.
func NewHoldQueue() *HoldQueue { return &HoldQueue{} }

// ThreadFor returns the thread state for src, creating it on first use.
func (q *HoldQueue) ThreadFor(src Source) *Thread {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.m == nil {
		q.m = map[string]*Thread{}
	}
	t := q.m[src.Key()]
	if t == nil {
		t = &Thread{src: src}
		q.m[src.Key()] = t
	}
	return t
}

// Reset drops every thread (tests and process teardown).
func (q *HoldQueue) Reset() {
	q.mu.Lock()
	q.m = map[string]*Thread{}
	q.mu.Unlock()
}

// TurnInput is one typed element of a Codex app-server turn input slice.
type TurnInput interface{ turnInput() }

// turnTextInput is a text element carrying the empty text_elements array the
// App server expects for a plain turn.
type turnTextInput struct {
	Type         string `json:"type"`
	Text         string `json:"text"`
	TextElements []any  `json:"text_elements"`
}

func (turnTextInput) turnInput() {}

// turnImageInput is a local image element referenced by its saved path.
type turnImageInput struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

func (turnImageInput) turnInput() {}

// NewTextTurnInput builds the plain text element the App server expects for a turn.
func NewTextTurnInput(text string) TurnInput {
	return turnTextInput{Type: "text", Text: text, TextElements: []any{}}
}

// NewImageTurnInput builds a local-image element referencing a saved path.
func NewImageTurnInput(path string) TurnInput {
	return turnImageInput{Type: "localImage", Path: path}
}

// TurnInputs builds the ordered typed input for a batch of held messages: all
// texts joined into one text element, then every attached image in order.
func TurnInputs(msgs []Message) []TurnInput {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.text != "" {
			texts = append(texts, m.text)
		}
		paths = append(paths, m.paths...)
	}
	input := make([]TurnInput, 0, len(texts)+len(paths))
	if len(texts) > 0 {
		input = append(input, turnTextInput{
			Type:         "text",
			Text:         joinTexts(texts),
			TextElements: []any{},
		})
	}
	for _, p := range paths {
		input = append(input, turnImageInput{Type: "localImage", Path: p})
	}
	return input
}

func joinTexts(texts []string) string {
	out := ""
	for i, t := range texts {
		if i > 0 {
			out += "\n\n"
		}
		out += t
	}
	return out
}
