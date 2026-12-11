package inboxreconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SameConversation reports whether an event's thread matches thread or sits directly under it separated by a delimiter.
func SameConversation(event, thread string) bool {
	if event == thread {
		return true
	}
	if !strings.HasPrefix(event, thread) {
		return false
	}
	c := event[len(thread)]
	return !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-')
}

// IsNewEvent reports whether ev has the model's new-event reference format ("new:<uint32>").
func IsNewEvent(ev string) bool {
	n, ok := strings.CutPrefix(ev, "new:")
	if !ok || n == "" {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil
}

// OrNewEvent formats an empty event ID as "a new event" for diagnostic logging.
func OrNewEvent(event string) string {
	if event == "" {
		return "a new event"
	}
	return event
}

// GroupJSONProblem reports whether err is a malformed model JSON answer that one correction may fix,
// rather than a transport or availability failure.
func GroupJSONProblem(err error, sentinels ...error) bool {
	for _, target := range sentinels {
		if errors.Is(err, target) {
			return true
		}
	}
	var syntax *json.SyntaxError
	var valueType *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &valueType)
}

// HigherTier compares tier ranks (noise < fyi < action), keeping a on an equal or unknown rank.
func HigherTier(a, b string, rank func(string) int) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// JSONText encodes v as compact JSON for prompt rendering.
func JSONText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// ArgsText formats raw JSON arguments as one compact line ("{}" when empty or invalid).
func ArgsText(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "{}"
	}
	return JSONText(v)
}

// IsConnectorChatKind reports whether a connector item is a person-to-person or group chat
// whose Context can bundle earlier messages around the newest one.
func IsConnectorChatKind(kind string) bool {
	return kind == "dm" || kind == "group" || kind == "mention"
}

// TriageConnectorLatestLine renders the newest-message boundary for a non-larkcli connector chat.
func TriageConnectorLatestLine(preview, sender string, oneLine func(string) string, clipRunes func(string, int) string) string {
	p := strings.TrimSpace(oneLine(preview))
	if p == "" {
		return ""
	}
	s := strings.TrimSpace(oneLine(sender))
	if s != "" && !strings.HasPrefix(p, s) {
		return clipRunes(s+": "+p, 400)
	}
	return clipRunes(p, 400)
}

// JoinDMFallbackEvents merges fallback-new entries in a direct chat into targetID in place, preserving the first
// participating entry's order and accumulating rule-floor metadata via caller callbacks.
func JoinDMFallbackEvents[E any](
	events []E,
	targetID string,
	existingOf func(*E) string,
	setExisting func(*E, string),
	appendMessages func(dst, src *E),
	recordFresh func(dst *E, src *E),
	recordAssigned func(dst *E),
	finalizeJoined func(dst *E),
) []E {
	out := events[:0]
	joined := -1
	for i := range events {
		e := events[i]
		fresh := existingOf(&e) == ""
		if !fresh && existingOf(&e) != targetID {
			out = append(out, e)
			continue
		}
		if joined < 0 {
			setExisting(&e, targetID)
			joined = len(out)
			out = append(out, e)
		} else {
			appendMessages(&out[joined], &e)
		}
		if fresh {
			recordFresh(&out[joined], &e)
		} else {
			recordAssigned(&out[joined])
		}
	}
	if joined >= 0 {
		finalizeJoined(&out[joined])
	}
	return out
}

// FoldNoiseEvents keeps noise folded into at most one open event per conversation atom, while preventing an
// existing noise event from absorbing higher-tier work and preserving rewritten direct-chat joins and settled events.
func FoldNoiseEvents[E any](
	events []E,
	openNoiseID string,
	noiseTier string,
	existingOf func(*E) string,
	setExisting func(*E, string),
	clearContinues func(*E),
	tierOf func(*E) string,
	passthrough func(*E) (curTier string, pass bool),
	appendMessages func(dst, src *E),
) []E {
	out := events[:0:0]
	noise := -1
	for i := range events {
		e := events[i]
		cur, pass := passthrough(&e)
		if pass {
			out = append(out, e)
			continue
		}
		et := tierOf(&e)
		if cur == noiseTier && et != "" && et != noiseTier {
			setExisting(&e, "")
		}
		isNoise := et == noiseTier || et == "" && cur == noiseTier
		if isNoise {
			if noise >= 0 {
				appendMessages(&out[noise], &e)
				continue
			}
			if existingOf(&e) == "" && openNoiseID != "" {
				setExisting(&e, openNoiseID)
				clearContinues(&e)
			}
			noise = len(out)
		}
		out = append(out, e)
	}
	return out
}

// ValidateGroupAnswer checks that a grouping model response assigns every message in fresh once and describes
// every referenced event with a valid tier, title, and known existing/continues target.
func ValidateGroupAnswer[A any, D any, S any, P any](
	fresh []string,
	assigns []A,
	assignFields func(A) (msg, ev string),
	descs []D,
	descEvent func(D) string,
	seen map[string]S,
	seenDone func(S) bool,
	buildPlanned func(ev string, msgs []string, d D, isNew bool, s S, hasSeen bool) (P, error),
) ([]P, error) {
	want := make(map[string]bool, len(fresh))
	for _, m := range fresh {
		want[m] = true
	}
	byEvent := make(map[string][]string)
	var order []string
	for _, a := range assigns {
		msg, ev := assignFields(a)
		if !want[msg] {
			return nil, fmt.Errorf("消息 %q 不是这一批的，或者归了两次", msg) // i18n-ignore: model-only correction feedback moved from inbox_group.go
		}
		delete(want, msg)
		if _, ok := byEvent[ev]; !ok {
			order = append(order, ev)
		}
		byEvent[ev] = append(byEvent[ev], msg)
	}
	if len(want) > 0 {
		var left []string
		for _, m := range fresh {
			if want[m] {
				left = append(left, m)
			}
		}
		return nil, fmt.Errorf("消息 %s 没有归到事件", strings.Join(left, "、")) // i18n-ignore: model-only correction feedback moved from inbox_group.go
	}
	described := make(map[string]int, len(descs))
	for i, d := range descs {
		ev := descEvent(d)
		if _, twice := described[ev]; twice {
			return nil, fmt.Errorf("事件 %q 写了两次", ev) // i18n-ignore: model-only correction feedback moved from inbox_group.go
		}
		described[ev] = i
	}
	out := make([]P, 0, len(order))
	for _, ev := range order {
		i, ok := described[ev]
		if !ok {
			return nil, fmt.Errorf("事件 %q 没有标题和分级", ev) // i18n-ignore: model-only correction feedback moved from inbox_group.go
		}
		isNew := IsNewEvent(ev)
		var s S
		hasSeen := false
		if !isNew {
			s, hasSeen = seen[ev]
			if !hasSeen {
				return nil, fmt.Errorf("事件 %q 不是查到的事", ev) // i18n-ignore: model-only correction feedback moved from inbox_group.go
			}
		}
		_ = seenDone
		pe, err := buildPlanned(ev, byEvent[ev], descs[i], isNew, s, hasSeen)
		if err != nil {
			return nil, err
		}
		out = append(out, pe)
	}
	return out, nil
}

// ValidateFallbackGroup checks a connector's structural fallback plan against fresh message IDs and listed
// candidate event IDs, returning planned items built by the caller's callbacks.
func ValidateFallbackGroup[A any, N any, P any](
	fresh []string,
	listed map[string]bool,
	assigns []A,
	assignFields func(A) (msg, ev string),
	newEvents []N,
	newFields func(N) (key string, msgs []string),
	makeExisting func(ev string) P,
	appendExisting func(*P, string),
	makeNew func(N) P,
) ([]P, error) {
	want := make(map[string]bool, len(fresh))
	for _, m := range fresh {
		want[m] = true
	}
	take := func(m string) error {
		if !want[m] {
			return fmt.Errorf("message %q is not one of the batch's, or placed twice", m)
		}
		delete(want, m)
		return nil
	}
	var out []P
	at := make(map[string]int)
	for _, a := range assigns {
		msg, ev := assignFields(a)
		if !listed[ev] {
			return nil, fmt.Errorf("event %q is not one of those it was given", ev)
		}
		if err := take(msg); err != nil {
			return nil, err
		}
		i, ok := at[ev]
		if !ok {
			i = len(out)
			at[ev] = i
			out = append(out, makeExisting(ev))
		}
		appendExisting(&out[i], msg)
	}
	keys := make(map[string]bool, len(newEvents))
	for _, n := range newEvents {
		key, msgs := newFields(n)
		if key == "" || keys[key] || len(msgs) == 0 {
			return nil, fmt.Errorf("new event %q: no key, a key twice, or no messages", key)
		}
		keys[key] = true
		for _, m := range msgs {
			if err := take(m); err != nil {
				return nil, err
			}
		}
		out = append(out, makeNew(n))
	}
	if len(want) > 0 {
		return nil, fmt.Errorf("%d message(s) placed nowhere", len(want))
	}
	return out, nil
}
