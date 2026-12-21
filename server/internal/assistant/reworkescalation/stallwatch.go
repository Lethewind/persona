package reworkescalation

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// One-week observation trial for execution stalls (owner decision 2026-12-16):
// during the trial the rework line only MARKS three semantic suspect patterns. It
// must not correct, sleep, switch models, count elapsed time/tokens/calls/diff size
// as a trigger, or change the existing quality-rework ladder. A supervisor samples
// the marks and classifies each into one of five buckets; missing evidence is
// unknown. The mark is a candidate for human sampling, never an escalation.

// Marker types are the only three allowed suspect patterns.
const (
	// MarkRepeatedConclusion: the same conclusion/verdict is restated without new evidence.
	MarkRepeatedConclusion = "repeated_conclusion"
	// MarkSameActionSameResult: the same operation is run and the observed result is unchanged.
	MarkSameActionSameResult = "same_action_same_result"
	// MarkRepeatedPromiseUnfulfilled: the same commitment is repeated but never implemented.
	MarkRepeatedPromiseUnfulfilled = "repeated_promise_unfulfilled"
)

// Semantic event kinds the marker understands.
const (
	EventConclusion = "conclusion"
	EventAction     = "action"
	EventPromise    = "promise"
)

// Classification buckets the supervisor samples marks into. The marker itself only
// proposes suspects; it never assigns confirmed_stall on its own.
const (
	ClassEffectiveWork  = "effective_work"
	ClassExternalWait   = "external_wait"
	ClassEnvBlocked     = "env_blocked"
	ClassConfirmedStall = "confirmed_stall"
	ClassUnknown        = "unknown"
)

var (
	// spinnerGlyphs are the braille/block frames a TUI redraws every tick.
	spinnerGlyphs = lazyre.New(`[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏◐◓◑◒⣾⣽⣻⢿⡿⣟⣯⣷]`)
	// dynamicNumbers strips counters, elapsed seconds, percentages and ids that make
	// semantically identical TUI frames look like different activity lines (the
	// "TUI false negative": raw-line dedup counted zero calls for animated frames).
	// The CJK units match observed TUI output from Chinese runtimes, not product copy.
	// i18n-ignore: pattern matches observed TUI output, not user-facing copy
	dynamicNumbers = lazyre.New(`[0-9]+(?:[.,][0-9]+)?\s*(?:ms|msec|s|sec|secs|second|seconds|min|mins|minute|minutes|h|hr|hour|hours|%|fps|行|秒|分|分钟|小时)?`)
	// ordinalWords strips retry/round counters ("attempt 2", "第 3 轮", "(第2次)")
	// that label the same episode rather than change its semantics.
	// i18n-ignore: pattern matches observed TUI output, not user-facing copy
	ordinalWords = lazyre.New(`(?:attempt|try|retry|round)[\s#:：-]*[0-9一二三四五六七八九十百]+|第\s*[0-9一二三四五六七八九十百]+\s*[轮次遍回]`)
	// emptyParens cleans the brackets left after their number/ordinal content is gone.
	// i18n-ignore: bracket class includes full-width characters from observed output
	emptyParens = lazyre.New(`[（(]\s*[）)]`)
	// whitespace runs collapse.
	whitespace = lazyre.New(`\s+`)
	// resultNumbers strips only numbers carrying a time/percentage unit, not bare counters.
	// i18n-ignore: pattern matches observed TUI output, not user-facing copy
	resultNumbers = lazyre.New(`[0-9]+(?:[.,][0-9]+)?\s*(?:ms|msec|s|sec|secs|second|seconds|min|mins|minute|minutes|h|hr|hour|hours|%|fps|秒|分|分钟|小时)`)
)

// NormalizeSemantic reduces an activity/conclusion/promise line to its semantic
// cluster key: spinner frames and changing counters collapse, wording is trimmed
// and lower-cased. It deliberately keeps the words/command so real progress
// (different edits, different findings) stays distinct. It never uses time, token,
// call or diff counts as input. For activity text a bare counter is display noise,
// so it is removed; compare result fingerprints with NormalizeResult instead.
func NormalizeSemantic(line string) string {
	return normalize(line, true)
}

// NormalizeResult reduces an observed operation result. It removes only frame noise,
// elapsed units and retry ordinals; bare business counts are KEPT because a change
// from "1 failed" to "0 failed" is a changed result (progress), not the same result.
func NormalizeResult(line string) string {
	return normalize(line, false)
}

func normalize(line string, stripBareNumbers bool) string {
	s := spinnerGlyphs.ReplaceAllString(line, " ")
	s = ordinalWords.ReplaceAllString(s, " ")
	if stripBareNumbers {
		s = dynamicNumbers.ReplaceAllString(s, " ")
	} else {
		// Strip only numbers carrying a time/percentage unit, not bare counters.
		s = resultNumbers.ReplaceAllString(s, " ")
	}
	s = emptyParens.ReplaceAllString(s, " ")
	s = strings.ToLower(s)
	s = strings.TrimSpace(s)
	s = whitespace.ReplaceAllString(s, " ")
	return s
}

// StallEvent is one semantically meaningful observation the hub feeds the marker:
// a repeated conclusion, an operation with its observed result, or a promise and
// whether it was delivered. Fields are unexported on purpose (the package adds no
// exported record); NewStallEvent is the single constructor and the marker reads
// them internally. The marker has no I/O.
type StallEvent struct {
	kind      string
	text      string
	action    string
	result    string
	delivered bool
	eventID   string
	roundID   string
}

// NewStallEvent builds one observation. kind is conclusion/action/promise; text is
// the conclusion/action/promise wording (already redacted by the hub); action and
// result are the operation identity and its observed result for action events;
// delivered reports whether a promise was implemented.
func NewStallEvent(kind, text, action, result string, delivered bool, eventID string) StallEvent {
	return StallEvent{kind: kind, text: text, action: action, result: result, delivered: delivered, eventID: eventID}
}

// WithRound attaches the independent message/round id. Multiple tool calls in one
// assistant message are parallel work and must not count as cross-round repeats.
func (e StallEvent) WithRound(roundID string) StallEvent {
	e.roundID = roundID
	return e
}

// RoundID returns the independent round/message id ("" when the hub did not supply one).
func (e StallEvent) RoundID() string { return e.roundID }

// Kind returns the event kind.
func (e StallEvent) Kind() string { return e.kind }

// StallMark is one suspect cluster. It is an observation candidate only; its fields
// stay unexported and callers read them through getters.
type StallMark struct {
	typ         string
	key         string
	occurrences int
	eventIDs    []string
}

// Type returns one of the Mark* constants.
func (m StallMark) Type() string { return m.typ }

// Key returns the normalized cluster key.
func (m StallMark) Key() string { return m.key }

// Occurrences is the number of repeated observations in the window.
func (m StallMark) Occurrences() int { return m.occurrences }

// EventIDs returns the evidence event ids.
func (m StallMark) EventIDs() []string { return slicesClone(m.eventIDs) }

// MarkStalls scans an ordered, already de-duplicated event stream and returns the
// three allowed suspect clusters. A cluster needs at least two occurrences in the
// current window; callers own windowing and cross-window aggregation. The function
// is deterministic and does not consult wall clock, token or call totals.
func MarkStalls(events []StallEvent) []StallMark {
	type cluster struct {
		typ    string
		key    string
		ids    []string
		rounds map[string]bool
		count  int // occurrences: distinct rounds when round ids exist, else events
	}
	var marks []*cluster
	index := map[string]int{}
	add := func(typ, key, id, roundID string) {
		if key == "" {
			return // unreadable/empty evidence cannot mark a stall
		}
		ck := typ + "\x00" + key
		if i, ok := index[ck]; ok {
			c := marks[i]
			// Parallel tool calls inside one assistant message are one round: count
			// the round once even when several tool_use ids share the fingerprint.
			if roundID != "" {
				if c.rounds[roundID] {
					if id != "" && !containsString(c.ids, id) {
						c.ids = append(c.ids, id)
					}
					return
				}
				c.rounds[roundID] = true
			}
			c.count++
			if id != "" && !containsString(c.ids, id) {
				c.ids = append(c.ids, id)
			}
			return
		}
		c := &cluster{typ: typ, key: key, ids: idList(id), rounds: map[string]bool{}}
		if roundID != "" {
			c.rounds[roundID] = true
		}
		c.count = 1
		index[ck] = len(marks)
		marks = append(marks, c)
	}
	for _, ev := range events {
		switch ev.kind {
		case EventConclusion:
			add(MarkRepeatedConclusion, NormalizeSemantic(ev.text), ev.eventID, ev.roundID)
		case EventAction:
			action := NormalizeSemantic(ev.action)
			if action == "" {
				action = NormalizeSemantic(ev.text)
			}
			result := NormalizeResult(ev.result)
			// Same operation and the same (normalized) result across rounds. An empty
			// result is missing evidence, not "unchanged": it must not mark.
			if action != "" && result != "" {
				add(MarkSameActionSameResult, action+" => "+result, ev.eventID, ev.roundID)
			}
		case EventPromise:
			if ev.delivered {
				continue // a fulfilled promise is real progress, never a mark
			}
			add(MarkRepeatedPromiseUnfulfilled, NormalizeSemantic(ev.text), ev.eventID, ev.roundID)
		}
	}
	out := make([]StallMark, 0, len(marks))
	for _, c := range marks {
		if c.count >= 2 {
			out = append(out, StallMark{typ: c.typ, key: c.key, occurrences: c.count, eventIDs: slicesClone(c.ids)})
		}
	}
	return out
}

func idList(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}

// Sample classes are the supervisor's five-bucket sampling classification. They are
// plain string constants so the library adds no named primitive; the class is the
// only place a mark becomes "confirmed", and the automatic marker never sets it.
const (
	// ClassVerdictEffectiveWork: the suspect cluster is actually productive work.
	ClassVerdictEffectiveWork = ClassEffectiveWork
	// ClassVerdictExternalWait: blocked on an external condition.
	ClassVerdictExternalWait = ClassExternalWait
	// ClassVerdictEnvBlocked: blocked by permission/environment.
	ClassVerdictEnvBlocked = ClassEnvBlocked
	// ClassVerdictConfirmedStall: sampled and confirmed stagnation.
	ClassVerdictConfirmedStall = ClassConfirmedStall
	// ClassVerdictUnknown: evidence is insufficient.
	ClassVerdictUnknown = ClassUnknown
)

// ValidSampleClass reports the closed five-bucket set.
func ValidSampleClass(v string) bool {
	switch v {
	case ClassVerdictEffectiveWork, ClassVerdictExternalWait, ClassVerdictEnvBlocked,
		ClassVerdictConfirmedStall, ClassVerdictUnknown:
		return true
	default:
		return false
	}
}
