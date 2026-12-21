package supervisequeue

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const ReadonlyStopKey = "readonly-stop:"

// Worker reports and decision notes share the same rate limits.
const (
	WorkerReportLimit  = 10
	WorkerReportWindow = 10 * time.Minute
)

func CriteriaWords(list []string) string {
	if len(list) == 0 {
		return "not set (judge by what the task is for; set it with task_scope)"
	}
	return strconv.Quote(strings.Join(list, "; "))
}

func JoinReportDetail(previous, next string) string {
	if previous == "" || previous == next {
		return next
	}
	return textfmt.ClipMiddle(previous+"\n—\n"+next, 3000)
}

func ReportFeedID(receiptKey string) string {
	return fmt.Sprintf("feed_report_%x", sha256.Sum256([]byte(receiptKey)))
}

func ReadonlyStopText(lang i18n.Lang, input assistantwire.ReadonlyStopDetails) string {
	details := assistantwire.NewReadonlyStopDetails(string(input.Tool), string(input.Reason))
	tool := string(details.Tool)
	if details.Tool == assistantwire.ReadonlyStopToolUnknown {
		tool = i18n.T(lang, "node-dispatch-readonly.unknown_tool")
	}
	reason := i18n.T(lang, "node-dispatch-readonly.category_"+string(details.Reason))
	return i18n.T(lang, "node-dispatch-readonly.supervisor_alert", i18n.Args{"tool": tool, "reason": reason})
}

// DigestDue selects the first deliverable signal from a batch.
type DigestDue struct{ next time.Time }

func (d *DigestDue) Add(at, notBefore, cooldown, batchUntil time.Time, immediate bool) {
	if notBefore.After(at) {
		at = notBefore
	}
	if !immediate {
		if cooldown.After(at) {
			at = cooldown
		}
		if batchUntil.After(at) {
			at = batchUntil
		}
	}
	if d.next.IsZero() || at.Before(d.next) {
		d.next = at
	}
}

func (d DigestDue) Wait(now time.Time) (time.Duration, bool) {
	if d.next.IsZero() {
		return 0, false
	}
	return max(0, d.next.Sub(now)), true
}

// FoldReportTime keeps the latest occurrence time when multiple reports share a queue slot.
// The original key supplies the time for older entries without a saved occurrence time.
func FoldReportTime(oldKey, newKey string, oldLatest, newLatest time.Time) time.Time {
	if oldKey == newKey {
		return laterReportTime(oldLatest, newLatest)
	}
	at := reportTime(newKey, newLatest)
	if at.IsZero() {
		return newLatest
	}
	return laterReportTime(reportTime(oldKey, oldLatest), at)
}

// StaleParkedReport reports whether the current park review already covers the report.
// Questions and delivery-association failures follow their own checks.
func StaleParkedReport(key string, latest, parkedAt time.Time, needsSeparateCheck, progressed bool) bool {
	if parkedAt.IsZero() || needsSeparateCheck || progressed {
		return false
	}
	at := reportTime(key, latest)
	return !at.IsZero() && !at.After(parkedAt)
}

func reportTime(key string, latest time.Time) time.Time {
	if !latest.IsZero() {
		return latest
	}
	at, _ := time.Parse(time.RFC3339Nano, key)
	return at
}

func laterReportTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// JoinReportEvidence appends distinct evidence to the older report's evidence up to the queue's limit.
func JoinReportEvidence(old, next []string) []string {
	evidence := slices.Clone(old)
	for _, item := range next {
		if !slices.Contains(evidence, item) && len(evidence) < 12 {
			evidence = append(evidence, item)
		}
	}
	return evidence
}

// ReportRate counts each session's recent reports. Its zero value is ready to use.
type ReportRate struct {
	mu   sync.Mutex
	seen map[[2]string][]time.Time
}

// Allow records a report at now if the session has made fewer than limit reports in the window.
func (r *ReportRate) Allow(machine, session string, now time.Time, limit int, window time.Duration) bool {
	ok, _ := r.AllowRetry(machine, session, now, limit, window)
	return ok
}

// AllowRetry records a report at now if the session has made fewer than limit reports in the window.
// When rejected, retryAfter is the remaining duration until the oldest active timestamp expires.
func (r *ReportRate) AllowRetry(machine, session string, now time.Time, limit int, window time.Duration) (bool, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[[2]string][]time.Time{}
	}
	key := [2]string{machine, session}
	kept := r.seen[key][:0]
	for _, at := range r.seen[key] {
		if now.Sub(at) < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		r.seen[key] = kept
		if len(kept) == 0 {
			return false, window
		}
		oldest := kept[0]
		for _, at := range kept[1:] {
			if at.Before(oldest) {
				oldest = at
			}
		}
		retry := window - now.Sub(oldest)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	r.seen[key] = append(kept, now)
	for other, list := range r.seen {
		if other != key && (len(list) == 0 || now.Sub(list[len(list)-1]) >= window) {
			delete(r.seen, other)
		}
	}
	return true, 0
}

// Release removes one recorded timestamp matching at for machine/session, used when a report is rejected after reservation.
func (r *ReportRate) Release(machine, session string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]string{machine, session}
	list := r.seen[key]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Equal(at) {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(r.seen, key)
			} else {
				r.seen[key] = list
			}
			return
		}
	}
}

// RetryAfterSeconds rounds a positive retry duration up to whole seconds (at least 1).
func RetryAfterSeconds(d time.Duration) int {
	if d <= time.Second {
		return 1
	}
	return int((d + time.Second - 1) / time.Second)
}

// NewReportRateLimitError marks a rate-limited report_to_supervisor call with its retry metadata.
func NewReportRateLimitError(limit int, window time.Duration, retryAfter int) ReportRateLimitError {
	return ReportRateLimitError{limit: limit, window: window, retryAfter: retryAfter}
}

// ReportRateLimitError marks a rate-limited report_to_supervisor call so callers receive structured retry metadata.
type ReportRateLimitError struct {
	limit      int
	window     time.Duration
	retryAfter int
}

func (e ReportRateLimitError) Error() string {
	return fmt.Sprintf("too many reports: at most %d in %d minutes; put what is left into one report later (retry in %ds)",
		e.limit, int(e.window.Minutes()), max(1, e.retryAfter))
}

// RetryAfterSeconds is how long the agent should wait before reporting again.
func (e ReportRateLimitError) RetryAfterSeconds() int {
	return e.retryAfter
}

const reportWaitExample = `{"kind":"blocked","phase":"waiting","text":"Need approval","wait_state":{"waiting_on":"user","wait_target":{"ref":"current chat","kind":"chat"},"reason":"Awaiting approval"}}`

const reportMinimalExample = `{"kind":"progress","text":"...","evidence":["..."]}`

// FormatReportArgsError translates raw JSON unmarshal errors for report_to_supervisor into actionable schema hints.
func FormatReportArgsError(err error) error {
	if err == nil {
		return nil
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		field := strings.TrimSpace(typeErr.Field)
		got := cmpOr(strings.TrimSpace(typeErr.Value), "invalid JSON value")
		switch field {
		case "evidence":
			return fmt.Errorf(`arguments: field "evidence" expects a JSON array of strings, e.g. ["tests passed","https://example.com/pr/1"] (got %s); example: %s`, got, reportMinimalExample)
		case "wait_state.wait_target", "wait_target":
			return fmt.Errorf(`arguments: field "wait_state.wait_target" expects a JSON object {"ref":"...","kind":"chat"} (got %s); example: %s`, got, reportWaitExample)
		case "wait_state":
			return fmt.Errorf(`arguments: field "wait_state" expects a JSON object (got %s); schema: "waiting_on":"user|external|dependency|date" (choose one), "wait_target":{"ref":"..."}, "reason":"..."; example: %s`, got, reportWaitExample)
		case "wait_state.waiting_on", "wait_state.wait_target.kind", "wait_state.wait_target.ref", "wait_state.reason":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, reportWaitExample)
		case "criteria":
			return fmt.Errorf(`arguments: field "criteria" expects a JSON array of objects [{"number":1,"state":"met","evidence":"..."}] (got %s)`, got)
		case "findings":
			return fmt.Errorf(`arguments: field "findings" expects a JSON array of objects [{"id":"...","summary":"...","next":"...","source":"..."}] (got %s)`, got)
		case "kind":
			return fmt.Errorf(`arguments: field "kind" expects a string: progress, question, blocked or done (got %s); example: %s`, got, reportMinimalExample)
		case "phase":
			return fmt.Errorf(`arguments: field "phase" expects a string: preparing, working, waiting, reviewing or done (got %s)`, got)
		case "step", "steps":
			return fmt.Errorf(`arguments: field %q expects an integer (got %s)`, field, got)
		case "urgent":
			return fmt.Errorf(`arguments: field "urgent" expects a boolean (got %s)`, got)
		case "text", "delivery_pr":
			return fmt.Errorf(`arguments: field %q expects a string (got %s); example: %s`, field, got, reportMinimalExample)
		default:
			if field != "" {
				return fmt.Errorf(`arguments: field %q has invalid JSON type (got %s); example: %s`, field, got, reportMinimalExample)
			}
			return fmt.Errorf(`arguments: expected a JSON object (got %s); example: %s`, got, reportMinimalExample)
		}
	}
	return fmt.Errorf(`arguments: invalid JSON (%v); pass a valid JSON object (or stdin "-" / --json-file), e.g. %s`, err, reportMinimalExample)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
