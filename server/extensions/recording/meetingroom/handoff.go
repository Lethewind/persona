package meetingroom

import (
	"strings"
	"sync"
	"time"
)

// handoff is one meeting-to-Agent handoff record, mirroring
// recordingwire.MeetingHandoff. The book keeps the last MeetingHandoffsKept
// (20), oldest dropped.
type handoff struct {
	ID         string
	At         time.Time
	Machine    string
	Session    string
	Title      string
	Transcript bool
	State      HandoffState
	Problem    string
}

// Handoff is the exported alias.
type Handoff = handoff

// handoffBook stores handoffs for one meeting (or the service-wide test
// registry; the host persists them in meeting.json).
type handoffBook struct {
	mu      sync.Mutex
	items   []*handoff
	now     func() time.Time
	maxKept int
}

func newHandoffBook() *handoffBook {
	return &handoffBook{now: time.Now, maxKept: maxHandoffsKept}
}

// SetClock injects the clock.
func (b *handoffBook) SetClock(now func() time.Time) { b.now = now }

// Add appends a handoff and trims to the cap. The state/problem are set by the
// caller after the send attempt.
func (b *handoffBook) Add(h *handoff) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h.At.IsZero() {
		h.At = b.now().UTC()
	}
	b.items = append(b.items, h)
	if len(b.items) > b.maxKept {
		b.items = b.items[len(b.items)-b.maxKept:]
	}
}

// List returns a copy newest? No: log order (oldest first), matching the
// persisted array.
func (b *handoffBook) List() []*handoff {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*handoff, len(b.items))
	copy(out, b.items)
	return out
}

// HandoffInput is the parsed POST .../handoff body.
type handoffInput struct {
	Machine    string
	Session    string
	Title      string
	Text       string
	Transcript bool
}

// HandoffInput is the exported alias.
type HandoffInput = handoffInput

// ParseHandoff validates and normalizes the handoff command. Title is one-line
// and capped at 120 runes; text is trimmed but never silently shortened: over
// 8000 runes is the same 400 text_too_long rejection as Core.
func ParseHandoff(in handoffInput) (handoffInput, error) {
	if strings.TrimSpace(in.Machine) == "" || strings.TrimSpace(in.Session) == "" {
		return handoffInput{}, ErrInvalidRequest
	}
	in.Text = strings.TrimSpace(in.Text)
	if runeCount(in.Text) > maxHandoffTextRunes {
		return handoffInput{}, ErrInvalidRequest
	}
	in.Title = cutRunes(oneLine(in.Title), maxHandoffTitleRunes)
	return in, nil
}

// handoffText is the Agent message composition input with the optional
// minutes/transcript sections. minutes may be markdown; transcript is already
// rendered [m:ss] lines and is middle-cut by the caller.
type handoffText struct {
	Title      string
	Started    string
	Text       string
	Calendar   string
	Minutes    string
	Transcript string
	Cut        bool
}

// HandoffText is the exported alias.
type HandoffText = handoffText

// BuildHandoffText renders the handoff prompt.
func BuildHandoffText(in HandoffText) string {
	return RenderHandoff(HandoffView{
		Title:      in.Title,
		Started:    in.Started,
		Text:       in.Text,
		Calendar:   in.Calendar,
		Minutes:    in.Minutes,
		Transcript: in.Transcript,
		Cut:        in.Cut,
	})
}

// HandoffVerdict classifies an attendee target for handoff. It ports the
// attendeeCheck verdict mapping the handoff route uses.
func HandoffVerdict(verdict string, persona bool) string {
	switch verdict {
	case VerdictNotAllowed:
		return HandoffNotAllowed
	case VerdictUnavailable:
		return HandoffUnavailable
	}
	if persona {
		return HandoffNotAgent
	}
	return ""
}
