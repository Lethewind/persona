package proto

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MethodSessionsSenders asks a node which of its sessions sent some lines into its Agents (#22324): owner_messages
// cannot tell an Agent typing into another Agent's pane from the owner typing there, except by the sender's own tool
// call, and the sessions that made those calls may be long gone from the node's session list while their transcripts
// are still on its disk. The manager sends each line's arrival time and a few runs of its words; the node answers
// with the sender's session, its tool, the pane it targeted and how long before the line it ran: never a transcript's
// words. A node from before the method answers it as an unknown method (docs/protocol/rolling-upgrade-compatibility.md).
const MethodSessionsSenders = "sessions.senders"

// The rule a line's sender is looked for by (#22324), one copy for the manager and the node: a sender's tool call ran
// in the SenderLookback before the line arrived (only before: an Agent often copies the owner's words into a report
// afterwards) and carries one of the line's runs of SenderWindowRunes runes, whitespace taken out (a shell may have
// quoted or wrapped them). A line shorter than a run is matched whole, only within SenderShortLookback: sends arrive
// within seconds, and a short line is in many calls. One under SenderShortMinRunes ("ok") has no runs: its words are in
// too many calls to tell a sender by them alone, so it is matched whole only against a call that may have gone to its
// own session (ShortSenderQueryFor, #28730).
const (
	SenderLookback      = 30 * time.Minute
	SenderShortLookback = 2 * time.Minute
	SenderWindowRunes   = 24
	SenderShortMinRunes = 6
)

// SenderWindows are the runs of words a sender's call must carry one of (the first, middle and last SenderWindowRunes
// runes without whitespace, or the whole of a shorter line) and how long before the line the call may have run; none
// for a line under SenderShortMinRunes.
func SenderWindows(words string) ([]string, time.Duration) {
	squashed := []rune(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, words))
	n := len(squashed)
	switch {
	case n < SenderShortMinRunes:
		return nil, 0
	case n <= SenderWindowRunes:
		return []string{string(squashed)}, SenderShortLookback
	}
	mid := (n - SenderWindowRunes) / 2
	out := []string{string(squashed[:SenderWindowRunes])}
	for _, w := range []string{string(squashed[mid : mid+SenderWindowRunes]), string(squashed[n-SenderWindowRunes:])} {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out, SenderLookback
}

// SenderQueryFor is the query for one line, key, that arrived at at in session (running in pane, "" when not known), by its
// words as the line's own text has them (before any masking: the sender's call has the original); false when the
// words are too short to tell a sender by. Only the runs leave the caller, never the words.
func SenderQueryFor(key string, at time.Time, session, pane, words string) (SenderQuery, bool) {
	windows, lookback := SenderWindows(words)
	if len(windows) == 0 {
		return SenderQuery{}, false
	}
	return SenderQuery{Key: key, At: at, Session: session, Pane: pane, Windows: windows, Lookback: int(lookback / time.Second)}, true
}

// ShortSenderQueryFor is the query for a line under SenderShortMinRunes, which SenderQueryFor gives none (#28730): an
// owner's "ok" or one-character approval. Its whole words, without whitespace, within SenderShortLookback, with
// Delivered set: such words are in many calls, so only a call that may have gone to session counts. False for a line
// SenderQueryFor has a query for, and for one with no words.
func ShortSenderQueryFor(key string, at time.Time, session, pane, words string) (SenderQuery, bool) {
	squashed := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, words)
	if n := utf8.RuneCountInString(squashed); n == 0 || n >= SenderShortMinRunes {
		return SenderQuery{}, false
	}
	return SenderQuery{Key: key, At: at, Session: session, Pane: pane, Windows: []string{squashed},
		Lookback: int(SenderShortLookback / time.Second), Delivered: true}, true
}

// LineSenderQueryFor is the query a typed line's sender is looked for by whatever its length: SenderQueryFor's, or
// ShortSenderQueryFor's for a line too short for runs. False only for a line with no words.
func LineSenderQueryFor(key string, at time.Time, session, pane, words string) (SenderQuery, bool) {
	if q, ok := SenderQueryFor(key, at, session, pane, words); ok {
		return q, true
	}
	return ShortSenderQueryFor(key, at, session, pane, words)
}

// SendersMaxLines and SendersMaxWindows bound one request.
const (
	SendersMaxLines   = 5000
	SendersMaxWindows = 3
)

// SendersRequest is a sessions.senders request: lines that arrived in sessions on this node.
type SendersRequest struct {
	Lines []SenderQuery `json:"lines"`
}

// SenderQuery is one line: a key the caller gives it (to find its answer by), when it arrived, in which session (never its own sender) and,
// when known, the pane that session runs in (a call aimed at that pane is preferred); the runs of its words without
// whitespace a sender's call must carry one of; how long before the line the call may have run.
type SenderQuery struct {
	Key      string    `json:"key"`
	At       time.Time `json:"at"`
	Session  string    `json:"session"`
	Pane     string    `json:"pane,omitempty"`
	Windows  []string  `json:"windows"`
	Lookback int       `json:"lookback_s"`
	// Delivered: a line too short for runs (ShortSenderQueryFor). Only a call that may have gone to Session counts: not
	// one aimed at another herdr pane than Pane, nor an agent_send naming another session by its id. An older node
	// ignores it and counts any call carrying the words, so a short line may be taken for an Agent's, never the
	// other way round.
	Delivered bool `json:"delivered,omitempty"`
}

// Valid: within the bounds, each line with a key, a time, a positive lookback and one to SendersMaxWindows runs.
func (r SendersRequest) Valid() bool {
	if len(r.Lines) == 0 || len(r.Lines) > SendersMaxLines {
		return false
	}
	for _, l := range r.Lines {
		if l.Key == "" || l.At.IsZero() || l.Lookback <= 0 || len(l.Windows) == 0 || len(l.Windows) > SendersMaxWindows {
			return false
		}
		for _, w := range l.Windows {
			if w == "" || len(w) > 256 {
				return false
			}
		}
	}
	return true
}

// SendersResult answers sessions.senders: a sender for each line one was found for, and what the read cost.
type SendersResult struct {
	Senders []SenderMatch `json:"senders"`
	Stats   SendersStats  `json:"stats"`
}

// SenderMatch is the session that sent the line of Key, the tool it sent it with, the pane that tool aimed at ("" when the
// call names none) and how long before the line it ran.
type SenderMatch struct {
	Key     string `json:"key"`
	Session string `json:"session"`
	Tool    string `json:"tool"`
	Pane    string `json:"pane,omitempty"`
	DelayMS int64  `json:"delay_ms"`
}

// SendersStats is what one answer read: transcript files looked at, read (in part, after their cached end), the
// bytes read, the sending calls known, how long it took; Complete false when it stopped at its deadline.
type SendersStats struct {
	Files     int   `json:"files"`
	Read      int   `json:"read"`
	Bytes     int64 `json:"bytes"`
	Calls     int   `json:"calls"`
	ElapsedMS int64 `json:"elapsed_ms"`
	Complete  bool  `json:"complete"`
}
