package claude

import (
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Claude Code's status line while it works (docs/protocol/protocol.md "Live
// status"): a spinner, the verb with an ellipsis and, in parentheses, the parts
// it has right now separated by "·". Only the screen has it (the transcript
// does not), so the node reads it off the pane while a client watches.

var (
	// StatusLineRE is the column-0 status-line matcher, exported so the node's
	// live-pane diagnostic test can report matching rows.
	StatusLineRE = lazyre.New(`^(\S) +([^\s….(][^….(]*?)(?:…|\.\.\.)\s*(.*)$`)
	retryLineRE  = lazyre.New(`^(\S) +(.+) · (?i:retrying) in \d+(?:\.\d+)?s · attempt (\d+)/(\d+)\s*$`)
	durationRE   = lazyre.New(`^(?:(\d+)h)?\s*(?:(\d+)m)?\s*(?:(\d+)s)?$`)
	tokensRE     = lazyre.New(`^([↓↑])\s*([\d.,]+)\s*([kKmM]?)\s*tokens?$`)
)

// NotSpinner are the column-0 marks Claude draws that are not a spinner: its
// replies, the prompt, quotes, tool output.
const NotSpinner = "⏺❯>⎿│|─━╭╰"

// ParseStatus finds the status line above Claude Code's input box and reads it.
// Rows are taken from the box's top rule upwards: blank and indented rows are
// skipped, and the first row that starts at column 0 is the status line or
// there is none — so a status line quoted further up is never taken.
func ParseStatus(text string) (proto.SessionLive, bool) {
	lines := screen.AboveInputBox(text)
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimRight(lines[i], " \t\u00a0")
		if l == "" || l[0] == ' ' || l[0] == '\t' {
			continue
		}
		return ParseStatusLine(l)
	}
	return proto.SessionLive{}, false
}

// ParseStatusLine parses one column-0 status row.
func ParseStatusLine(line string) (proto.SessionLive, bool) {
	if live, ok := ParseRetryStatusLine(line); ok {
		return live, true
	}
	m := StatusLineRE.FindStringSubmatch(line)
	if m == nil {
		return proto.SessionLive{}, false
	}
	spin, _ := utf8.DecodeRuneInString(m[1])
	if unicode.IsLetter(spin) || unicode.IsDigit(spin) || strings.ContainsRune(NotSpinner, spin) {
		return proto.SessionLive{}, false
	}
	live := proto.SessionLive{Verb: strings.TrimSpace(m[2])}
	rest := strings.TrimSpace(m[3])
	if rest == "" {
		return live, true
	}
	inside, ok := strings.CutPrefix(rest, "(")
	closing := strings.IndexByte(inside, ')')
	if !ok || closing < 0 {
		return proto.SessionLive{}, false // text after the verb that is not its parenthesis
	}
	for _, part := range strings.Split(inside[:closing], "·") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "thinking") {
			live.Thinking = true
		} else if d, ok := strings.CutPrefix(part, "thought for "); ok {
			live.ThoughtS, _ = ParseDuration(d)
		} else if t := tokensRE.FindStringSubmatch(part); t != nil {
			if t[1] == "↓" { // ↑ is the input sent so far, not what it wrote
				live.TokensDown = ParseCount(t[2], t[3])
			}
		} else if s, ok := ParseDuration(part); ok {
			live.ElapsedS = s
		} // anything else ("esc to interrupt", hints) is not ours
	}
	return live, true
}

// ParseRetryStatusLine reads the retry banner Claude draws above the input box:
// "✻ 429 … · retrying in 4s · attempt 5/10". The countdown is deliberately
// left out; a new attempt is what changes the value.
func ParseRetryStatusLine(line string) (proto.SessionLive, bool) {
	m := retryLineRE.FindStringSubmatch(line)
	if m == nil {
		return proto.SessionLive{}, false
	}
	spin, _ := utf8.DecodeRuneInString(m[1])
	if unicode.IsLetter(spin) || unicode.IsDigit(spin) || strings.ContainsRune(NotSpinner, spin) {
		return proto.SessionLive{}, false
	}
	attempt, attemptErr := strconv.Atoi(m[3])
	maxAttempts, maxErr := strconv.Atoi(m[4])
	message := strings.TrimSpace(m[2])
	if attemptErr != nil || maxErr != nil || attempt <= 0 || maxAttempts <= 0 || message == "" {
		return proto.SessionLive{}, false
	}
	return proto.SessionLive{RetryError: message, RetryAttempt: attempt, RetryMax: maxAttempts}, true
}

// ParseDuration reads "2s", "1m 5s", "1h 2m 3s" (and "2m", "1h") as seconds.
func ParseDuration(s string) (int, bool) {
	m := durationRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || m[1]+m[2]+m[3] == "" {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.Atoi(m[3])
	return h*3600 + mi*60 + sec, true
}

// ParseCount reads "22.8" "k" as 22800 ("1,234" as 1234).
func ParseCount(num, unit string) int {
	f, err := strconv.ParseFloat(strings.ReplaceAll(num, ",", ""), 64)
	if err != nil {
		return 0
	}
	switch unit {
	case "k", "K":
		f *= 1e3
	case "m", "M":
		f *= 1e6
	}
	return int(math.Round(f))
}

// SameLive compares two status lines without when they were read.
func SameLive(a, b *proto.SessionLive) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	x.At, y.At = "", ""
	return x == y
}

// MergeLive applies the retry-banner carry-over and the change/end gate of the
// node's live watch. A retry banner has no counters of its own, so while it is
// on screen the last ordinary metrics are kept; the current thinking state is
// not carried over. It returns the line to emit and whether to emit it at all:
// false when the watch has ended or the line is unchanged from prev. A nil line
// with true is a line that went away: it goes out as live: null. The caller owns
// the ordering lock and stores the returned line as the last one.
func MergeLive(prev, l *proto.SessionLive, ended bool) (*proto.SessionLive, bool) {
	if l != nil && l.RetryError != "" && prev != nil {
		if l.Verb == "" {
			l.Verb = prev.Verb
		}
		if l.ElapsedS == 0 {
			l.ElapsedS = prev.ElapsedS
		}
		if l.TokensDown == 0 {
			l.TokensDown = prev.TokensDown
		}
		if l.ThoughtS == 0 {
			l.ThoughtS = prev.ThoughtS
		}
	}
	if ended || SameLive(l, prev) {
		return nil, false
	}
	return l, true
}
