package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// RefusalError wraps ErrRefused with the candidate models tried before the call failed.
type RefusalError struct {
	Message string
	Models  []string
}

func (e *RefusalError) Error() string {
	if e.Message == "" {
		return ErrRefused.Error()
	}
	return ErrRefused.Error() + ": " + e.Message
}

func (e *RefusalError) Unwrap() error { return ErrRefused }

// UnreadableOutputError wraps ErrUnreadableOutput with the candidate models tried before the call failed.
type UnreadableOutputError struct {
	Message string
	Models  []string
}

func (e *UnreadableOutputError) Error() string {
	if e.Message == "" {
		return ErrUnreadableOutput.Error()
	}
	return ErrUnreadableOutput.Error() + ": " + e.Message
}

func (e *UnreadableOutputError) Unwrap() error { return ErrUnreadableOutput }

// Split cause names returned by SplitCauseOf.
const (
	SplitCauseRefused    = "refused"
	SplitCauseUnreadable = "unreadable"
)

// SplitCauseOf is the single classification entry point for errors handled by binary-split or skip logic.
func SplitCauseOf(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrRefused):
		return SplitCauseRefused, true
	case errors.Is(err, ErrUnreadableOutput):
		return SplitCauseUnreadable, true
	default:
		return "", false
	}
}

// RefusedModels returns a copy of the candidate models carried by a RefusalError in err's chain.
func RefusedModels(err error) []string {
	var re *RefusalError
	if !errors.As(err, &re) || len(re.Models) == 0 {
		return nil
	}
	return slices.Clone(re.Models)
}

// SplitModels returns a copy of the candidate models carried by either UnreadableOutputError or RefusalError.
func SplitModels(err error) []string {
	var ue *UnreadableOutputError
	if errors.As(err, &ue) && len(ue.Models) > 0 {
		return slices.Clone(ue.Models)
	}
	return RefusedModels(err)
}

func newRefusalError(attempts []Attempt, fallback string) *RefusalError {
	return &RefusalError{
		Message: chainFailureMessage(attempts, fallback),
		Models:  attemptedModels(attempts),
	}
}

func newUnreadableOutputError(attempts []Attempt, fallback string) *UnreadableOutputError {
	return &UnreadableOutputError{
		Message: chainFailureMessage(attempts, fallback),
		Models:  attemptedModels(attempts),
	}
}

func chainFailureMessage(attempts []Attempt, fallback string) string {
	if len(attempts) <= 1 {
		return fallback
	}
	parts := make([]string, 0, len(attempts))
	for _, a := range attempts {
		parts = append(parts, fmt.Sprintf("%s: %s", cmpOr(strings.TrimSpace(a.Model), "unknown"), cmpOr(strings.TrimSpace(a.Reason), ReasonError)))
	}
	return strings.Join(parts, "; ")
}

// RefusalReason strips the common refusal and RPC prefixes from err, leaving only the short hub reason.
func RefusalReason(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimPrefix(err.Error(), ErrRefused.Error())
	msg = strings.TrimSpace(strings.TrimPrefix(msg, ":"))
	msg = strings.TrimSpace(strings.TrimPrefix(msg, "model.complete:"))
	if msg == "" {
		return "模型拒答"
	}
	return msg
}

// SplitReason strips the sentinel and RPC prefixes from err according to cause, preserving RefusalReason
// byte-for-byte for refusal causes.
func SplitReason(cause string, err error) string {
	if cause == SplitCauseRefused {
		return RefusalReason(err)
	}
	if err == nil {
		return ""
	}
	msg := strings.TrimPrefix(err.Error(), ErrUnreadableOutput.Error())
	msg = strings.TrimSpace(strings.TrimPrefix(msg, ":"))
	msg = strings.TrimSpace(strings.TrimPrefix(msg, "model.complete:"))
	if msg == "" {
		return "回复截断或不可解析"
	}
	return msg
}

// SplitOutcome describes what SplitOn did with a failed splittable batch.
type SplitOutcome string

const (
	SplitOutcomeSplit   SplitOutcome = "split"
	SplitOutcomeSkipped SplitOutcome = "skipped"
)

// SplitPolicy bounds how SplitOn and ResolveSplit halve a batch.
// MinBatch is the largest batch size that is not split further (<=1 splits down to single items).
// MaxDepth caps how many times a batch may be halved:
//   - >0: split at most MaxDepth levels
//   - 0: unlimited (split until len(items) <= MinBatch)
//   - <0: never split (skip immediately)
type SplitPolicy struct {
	MinBatch int
	MaxDepth int
}

// CanSplit reports whether a batch of length n at depth may be halved under policy.
func (p SplitPolicy) CanSplit(n, depth int) bool {
	minBatch := p.MinBatch
	if minBatch < 1 {
		minBatch = 1
	}
	return n > minBatch && p.MaxDepth >= 0 && (p.MaxDepth == 0 || depth < p.MaxDepth)
}

// Halve splits items in order using the exact cut point shared by SplitOn and ResolveSplit.
func Halve[T any](items []T) (left, right []T) {
	half := len(items) / 2
	return items[:half], items[half:]
}

// SplitLeaf is one leaf produced by ResolveSplit: either an existing batch that already has a stored
// answer (Matched == true) or an unanswered batch to send to the model at Depth (Matched == false).
type SplitLeaf[T any] struct {
	Items   []T
	Depth   int
	Matched bool
}

// ResolveSplit walks the exact deterministic binary split tree of SplitOn for items under policy:
//   - If matched(items) is true, it returns the single matched batch without descending.
//   - If matched(items) is false and any descendant in the split tree is matched, it returns the minimal
//     ordered list of matched sub-batches and unmatched leaves so matched work can be replayed and only
//     never-answered leaves are sent to the model.
//   - If neither items nor any descendant is matched, it collapses back to the single original batch
//     (Matched: false, Depth: 0) so an unsplit batch is not broken up unnecessarily.
func ResolveSplit[T any](items []T, policy SplitPolicy, matched func(batch []T) bool) []SplitLeaf[T] {
	leaves, _ := resolveSplit(items, 0, policy, matched)
	return leaves
}

func resolveSplit[T any](items []T, depth int, policy SplitPolicy, matched func(batch []T) bool) ([]SplitLeaf[T], bool) {
	if matched(items) {
		return []SplitLeaf[T]{{Items: items, Depth: depth, Matched: true}}, true
	}
	if !policy.CanSplit(len(items), depth) {
		return []SplitLeaf[T]{{Items: items, Depth: depth, Matched: false}}, false
	}
	left, right := Halve(items)
	ll, lAny := resolveSplit(left, depth+1, policy, matched)
	rl, rAny := resolveSplit(right, depth+1, policy, matched)
	if !lAny && !rAny {
		return []SplitLeaf[T]{{Items: items, Depth: depth, Matched: false}}, false
	}
	out := make([]SplitLeaf[T], 0, len(ll)+len(rl))
	out = append(out, ll...)
	out = append(out, rl...)
	return out, true
}

// SplitOn calls fn on items. When SplitCauseOf(err) reports SplitCauseRefused, it never halves or
// retries: it immediately reports SplitOutcomeSkipped to onFailed (when non-nil) and returns nil.
// When SplitCauseOf(err) reports SplitCauseUnreadable, it halves items in order and retries each
// half until len(items) <= max(1, policy.MinBatch) or policy.MaxDepth is reached, reporting
// SplitOutcomeSplit before halving or SplitOutcomeSkipped when no further split is allowed.
// Returns the total number of fn calls made across the split tree and any non-splittable error (which
// stops immediately).
func SplitOn[T any](
	items []T,
	policy SplitPolicy,
	fn func(batch []T) error,
	onFailed func(batch []T, cause string, outcome SplitOutcome, err error),
) (int, error) {
	calls := 0
	err := splitOn(items, 0, policy, fn, onFailed, &calls)
	return calls, err
}

func splitOn[T any](
	items []T,
	depth int,
	policy SplitPolicy,
	fn func(batch []T) error,
	onFailed func(batch []T, cause string, outcome SplitOutcome, err error),
	calls *int,
) error {
	*calls++
	err := fn(items)
	if err == nil {
		return nil
	}
	cause, splittable := SplitCauseOf(err)
	if !splittable {
		return err
	}
	if cause == SplitCauseRefused || !policy.CanSplit(len(items), depth) {
		if onFailed != nil {
			onFailed(items, cause, SplitOutcomeSkipped, err)
		}
		return nil
	}
	if onFailed != nil {
		onFailed(items, cause, SplitOutcomeSplit, err)
	}
	left, right := Halve(items)
	if err := splitOn(left, depth+1, policy, fn, onFailed, calls); err != nil {
		return err
	}
	return splitOn(right, depth+1, policy, fn, onFailed, calls)
}

func attemptedModels(attempts []Attempt) []string {
	var out []string
	for _, a := range attempts {
		m := strings.TrimSpace(a.Model)
		if m == "" || slices.Contains(out, m) {
			continue
		}
		out = append(out, m)
	}
	return out
}
